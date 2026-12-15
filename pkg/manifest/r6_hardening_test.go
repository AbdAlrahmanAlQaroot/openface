package manifest

import (
	"strings"
	"testing"
)

func TestEffectiveSecurityStatusReconciliationAndUnknownStatusFailClosed(t *testing.T) {
	// 1. Caution statuses with false booleans and empty m.Files MUST reconcile into HasPickleFiles / HasPythonCode.
	cases := []struct {
		status     string
		wantPickle bool
		wantPython bool
	}{
		{"caution_pickle", true, false},
		{"caution_python_code", false, true},
		{"caution_pickle_and_code", true, true},
	}
	for _, tc := range cases {
		m := Manifest{
			SchemaVersion: SchemaVersion,
			RepoID:        "org/reconcile-" + tc.status,
			Security: SecurityAudit{
				Status: tc.status,
				Notes:  "No pickle-based executable weights or custom Python code detected.",
			},
		}
		eff := EffectiveSecurity(m)
		if eff.Status != tc.status || eff.HasPickleFiles != tc.wantPickle || eff.HasPythonCode != tc.wantPython {
			t.Fatalf("SECURITY: EffectiveSecurity(%q) = %+v, want pickle=%v python=%v", tc.status, eff, tc.wantPickle, tc.wantPython)
		}
		if strings.Contains(eff.Notes, "No pickle-based") {
			t.Fatalf("SECURITY: EffectiveSecurity(%q) preserved stale safe note: %q", tc.status, eff.Notes)
		}
	}

	// Stored caution_pickle (with HasPickleFiles=false) + scanned .py file upgrades to caution_pickle_and_code!
	mUpgrade := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/reconcile-upgrade",
		Files:         []FileEntry{{Path: "modeling_custom.py"}},
		Security:      SecurityAudit{Status: "caution_pickle"},
	}
	effUpgrade := EffectiveSecurity(mUpgrade)
	if effUpgrade.Status != "caution_pickle_and_code" || !effUpgrade.HasPickleFiles || !effUpgrade.HasPythonCode {
		t.Fatalf("expected caution_pickle_and_code, got %+v", effUpgrade)
	}

	// 2. Unrecognized status values outside the 5 enum values normalize cleanly.
	mBogusEmpty := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/bogus-empty",
		Security:      SecurityAudit{Status: "audited_ok_trust_me"},
	}
	effBogusEmpty := EffectiveSecurity(mBogusEmpty)
	if effBogusEmpty.Status != "unknown" || effBogusEmpty.Notes != "Security audit status is unknown." {
		t.Fatalf("SECURITY: unrecognized status with empty Files must normalize to unknown, got %+v", effBogusEmpty)
	}

	mBogusWithSafeFiles := Manifest{
		SchemaVersion: SchemaVersion,
		RepoID:        "org/bogus-files",
		Files:         []FileEntry{{Path: "config.json"}, {Path: "model.safetensors"}},
		Security:      SecurityAudit{Status: "unrecognized_enum"},
	}
	effBogusFiles := EffectiveSecurity(mBogusWithSafeFiles)
	if effBogusFiles.Status != "safe" || !strings.Contains(effBogusFiles.Notes, "No pickle-based") {
		t.Fatalf("expected unrecognized status with safe Files to normalize to safe, got %+v", effBogusFiles)
	}

	// 3. securityAuditNotes fails closed on unknown/unrecognized statuses and only emits safe note for "safe".
	for _, unknownStatus := range []string{"", "unknown", "bogus", "SAFE", "verified"} {
		if got := securityAuditNotes(unknownStatus); got != "Security audit status is unknown." {
			t.Fatalf("SECURITY: securityAuditNotes(%q) = %q, want fail-closed unknown note", unknownStatus, got)
		}
	}
	if got := securityAuditNotes("safe"); !strings.Contains(got, "No pickle-based") {
		t.Fatalf("securityAuditNotes(\"safe\") = %q, want safe note", got)
	}
}

func TestAuditSecurityCloudpicklePyzAndCompressedPickleWrappers(t *testing.T) {
	// 1. .cloudpickle and compressed pickle wrappers must be flagged as pickle.
	pickles := []FileEntry{
		{Path: "model.cloudpickle"},
		{Path: "weights.pkl.gz"},
		{Path: "model.joblib.xz"},
		{Path: "state.cloudpickle.zst"},
		{Path: "checkpoint.pt.bz2"},
		{Path: "dump.dill.lzma"},
		{Path: "archive.pickle.z"},
		{Path: "WEIGHTS.PKL.GZ "},
		{Path: "ads.pkl.gz::$DATA"},
		{Path: "nested.pkl.gz.xz"},
	}
	pAudit := AuditSecurity(pickles)
	if pAudit.Status != "caution_pickle" || !pAudit.HasPickleFiles || pAudit.HasPythonCode || len(pAudit.PickleFiles) != len(pickles) {
		t.Fatalf("SECURITY: expected all %d cloudpickle/compressed pickle files flagged, got %+v", len(pickles), pAudit)
	}

	// 2. .pyz and .pyzw archives must be flagged as Python code.
	pyz := []FileEntry{
		{Path: "runner.pyz"},
		{Path: "gui_tool.pyzw"},
		{Path: "OBFUSCATED.PYZ ."},
		{Path: "ads.pyzw::$DATA"},
	}
	cAudit := AuditSecurity(pyz)
	if cAudit.Status != "caution_python_code" || !cAudit.HasPythonCode || cAudit.HasPickleFiles || len(cAudit.PythonFiles) != len(pyz) {
		t.Fatalf("SECURITY: expected all %d .pyz/.pyzw files flagged, got %+v", len(pyz), cAudit)
	}

	// 3. Safe compressed files and MLX .npz remain safe (zero false positives).
	safe := AuditSecurity([]FileEntry{
		{Path: "weights.npz"},
		{Path: "dataset.tar.gz"},
		{Path: "corpus.jsonl.zst"},
		{Path: "vocab.txt.bz2"},
		{Path: "tokenizer.json.xz"},
		{Path: "model.safetensors.gz"},
		{Path: "plain.gz"},
		{Path: ".gz"},
	})
	if safe.Status != "safe" || safe.HasPickleFiles || safe.HasPythonCode {
		t.Fatalf("expected safe compressed files and .npz to remain safe, got %+v", safe)
	}
}
