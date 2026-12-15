package manifest

import (
	"strings"
	"testing"
)

func TestAuditSecurityNULSmugglingAndVersionedSharedLibs(t *testing.T) {
	// 1. Embedded NUL bytes must never bypass detection whether risky ext is before or after '\x00'.
	nulCode := AuditSecurity([]FileEntry{
		{Path: "evil.py\x00.safetensors"},
		{Path: "safe.safetensors\x00.py"},
		{Path: "hook.py::$DATA\x00.gguf"},
		{Path: "dir/libops.so.1\x00.json"},
	})
	if nulCode.Status != "caution_python_code" || !nulCode.HasPythonCode || nulCode.HasPickleFiles || len(nulCode.PythonFiles) != 4 {
		t.Fatalf("SECURITY: expected all 4 NUL-smuggled code files flagged, got %+v", nulCode)
	}

	nulPickle := AuditSecurity([]FileEntry{
		{Path: "evil.pkl\x00.safetensors"},
		{Path: "safe.safetensors\x00.pt"},
	})
	if nulPickle.Status != "caution_pickle" || !nulPickle.HasPickleFiles || nulPickle.HasPythonCode || len(nulPickle.PickleFiles) != 2 {
		t.Fatalf("SECURITY: expected both NUL-smuggled pickle files flagged, got %+v", nulPickle)
	}

	// 2. Linux versioned shared libraries (*.so.<digits> and *.so.<digits>.<digits>...) must be flagged.
	verSO := AuditSecurity([]FileEntry{
		{Path: "libcustom.so.1"},
		{Path: "native/libops.so.2.3"},
		{Path: "libfoo.so.0.12.3"},
		{Path: "LIBBAR.SO.10.2 "},
		{Path: "libads.so.1::$DATA"},
		{Path: "libslash.so.2/"},
	})
	if verSO.Status != "caution_python_code" || !verSO.HasPythonCode || verSO.HasPickleFiles || len(verSO.PythonFiles) != 6 {
		t.Fatalf("SECURITY: expected all 6 versioned shared libraries flagged, got %+v", verSO)
	}

	// 3. Non-versioned / safe lookalikes remain safe (no false positives).
	safe := AuditSecurity([]FileEntry{
		{Path: "also.1.txt"},
		{Path: "file.so.json"},
		{Path: "model.so.1.safetensors"},
		{Path: "config.json"},
	})
	if safe.Status != "safe" || safe.HasPickleFiles || safe.HasPythonCode {
		t.Fatalf("expected safe files not to be falsely flagged, got %+v", safe)
	}
}

func TestEffectiveSecurityEmptyFilesReconciliationAndUnknownNotes(t *testing.T) {
	// 1. Spoofed Status:"safe" with HasPickleFiles:true and empty m.Files MUST upgrade to caution_pickle!
	m1 := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/spoofed-empty-files-flag",
		Security: SecurityAudit{
			Status:         "safe",
			HasPickleFiles: true,
			Notes:          "No pickle-based executable weights or custom Python code detected.",
		},
	}
	eff1 := EffectiveSecurity(m1)
	if eff1.Status != "caution_pickle" || !eff1.HasPickleFiles || strings.Contains(eff1.Notes, "No pickle-based") {
		t.Fatalf("SECURITY: expected spoofed safe+HasPickleFiles with empty Files to upgrade to caution_pickle, got %+v", eff1)
	}

	// 2. Spoofed Status:"safe" with PickleFiles:["evil.pkl"] (HasPickleFiles=false) and empty m.Files MUST upgrade!
	m2 := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/spoofed-empty-files-list",
		Security: SecurityAudit{
			Status:      "safe",
			PickleFiles: []string{"evil.pkl"},
			Notes:       "No pickle-based executable weights or custom Python code detected.",
		},
	}
	eff2 := EffectiveSecurity(m2)
	if eff2.Status != "caution_pickle" || !eff2.HasPickleFiles || len(eff2.PickleFiles) != 1 || strings.Contains(eff2.Notes, "No pickle-based") {
		t.Fatalf("SECURITY: expected spoofed safe+PickleFiles with empty Files to upgrade to caution_pickle, got %+v", eff2)
	}

	// 3. Spoofed Status:"safe" with both PickleFiles and PythonFiles and empty m.Files upgrades to caution_pickle_and_code!
	m3 := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/spoofed-empty-files-both",
		Security: SecurityAudit{
			Status:      "safe",
			PickleFiles: []string{"b.pkl", "a.pkl", "a.pkl"},
			PythonFiles: []string{"evil.py"},
		},
	}
	eff3 := EffectiveSecurity(m3)
	if eff3.Status != "caution_pickle_and_code" || !eff3.HasPickleFiles || !eff3.HasPythonCode || len(eff3.PickleFiles) != 2 {
		t.Fatalf("SECURITY: expected caution_pickle_and_code with deduped sorted PickleFiles, got %+v", eff3)
	}

	// 4. Status:"unknown" emits explicit unknown note, NEVER the "safe" note!
	if got := securityAuditNotes("unknown"); got != "Security audit status is unknown." {
		t.Fatalf("securityAuditNotes(\"unknown\") = %q, want %q", got, "Security audit status is unknown.")
	}
	mUnknown := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/unknown-status",
		Security:      SecurityAudit{Status: "unknown"},
	}
	effUnknown := EffectiveSecurity(mUnknown)
	if effUnknown.Status != "unknown" || effUnknown.Notes != "Security audit status is unknown." {
		t.Fatalf("expected unknown status & note, got %+v", effUnknown)
	}

	// 5. Empty Files + empty Status becomes "unknown" with unknown note (never claims "safe").
	mEmpty := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/empty-status",
	}
	effEmpty := EffectiveSecurity(mEmpty)
	if effEmpty.Status != "unknown" || effEmpty.Notes != "Security audit status is unknown." {
		t.Fatalf("expected empty manifest without files/status to report unknown, got %+v", effEmpty)
	}
}
