package manifest

import "testing"

func TestAuditSecurityCompressedAndArchiveWrappedPythonAndNativeCode(t *testing.T) {
	riskyCode := []FileEntry{
		{Path: "modeling.py.gz"},
		{Path: "helper.pyc.gz"},
		{Path: "payload.so.gz"},
		{Path: "libfoo.so.1.gz"},
		{Path: "libfoo.so.1.2.3.tar.gz"},
		{Path: "native.dll.zip"},
		{Path: "libfoo.dylib.tar.gz"},
		{Path: "custom.py.tar.gz"},
		{Path: "deep.py.tar.gz.bz2.xz.zst"},
		{Path: "trailing.py.gz."},
		{Path: "ads.dll.zip::$DATA"},
	}
	audit := AuditSecurity(riskyCode)
	if audit.Status != "caution_python_code" || audit.HasPickleFiles || !audit.HasPythonCode || len(audit.PythonFiles) != len(riskyCode) {
		t.Fatalf("SECURITY: expected all %d archive/compressed code files flagged as caution_python_code, got %+v", len(riskyCode), audit)
	}

	// Verify each individual file triggers caution_python_code on its own.
	for _, fe := range riskyCode {
		single := AuditSecurity([]FileEntry{fe})
		if single.Status != "caution_python_code" || !single.HasPythonCode || single.HasPickleFiles {
			t.Errorf("SECURITY: AuditSecurity(%q) = %+v, want caution_python_code", fe.Path, single)
		}
	}

	// Mixed wrapped pickle + wrapped Python/native code yields caution_pickle_and_code.
	mixed := AuditSecurity([]FileEntry{
		{Path: "weights.pkl.tar.gz"},
		{Path: "modeling.py.gz"},
	})
	if mixed.Status != "caution_pickle_and_code" || !mixed.HasPickleFiles || !mixed.HasPythonCode {
		t.Fatalf("expected caution_pickle_and_code for mixed wrapped files, got %+v", mixed)
	}

	// Benign archives and .npz must remain "safe".
	benign := []FileEntry{
		{Path: "dataset.tar.gz"},
		{Path: "model.safetensors.tar.gz"},
		{Path: "code.zip"},
		{Path: "weights.npz"},
		{Path: "readme.md.gz"},
		{Path: "archive.tar"},
	}
	safeAudit := AuditSecurity(benign)
	if safeAudit.Status != "safe" || safeAudit.HasPickleFiles || safeAudit.HasPythonCode {
		t.Fatalf("expected benign archives and .npz to remain safe, got %+v", safeAudit)
	}
}
