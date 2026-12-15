package manifest

import "testing"

func TestAuditSecurityArchiveWrappedPicklesAndSafeArchives(t *testing.T) {
	risky := []FileEntry{
		{Path: "checkpoint.pth.tar"},
		{Path: "model_best.pt.tar"},
		{Path: "weights.pkl.tar.gz"},
		{Path: "weights.pkl.tgz"},
		{Path: "weights.pkl.zip"},
		{Path: "weights.pkl.tbz2"},
		{Path: "weights.pkl.txz"},
		{Path: "weights.pkl.tar.gz.xz"},
		{Path: "deep.pkl.tar.gz.bz2.xz.zst"},
	}
	audit := AuditSecurity(risky)
	if audit.Status != "caution_pickle" || !audit.HasPickleFiles || audit.HasPythonCode || len(audit.PickleFiles) != len(risky) {
		t.Fatalf("SECURITY: expected all %d archive-wrapped pickle files flagged as caution_pickle, got %+v", len(risky), audit)
	}

	benign := []FileEntry{
		{Path: "dataset.tar.gz"},
		{Path: "archive.tar"},
		{Path: "data.tgz"},
		{Path: "model.safetensors.tar.gz"},
		{Path: "code.zip"},
		{Path: "weights.npz"},
		{Path: ".tar"},
		{Path: ".zip"},
	}
	safeAudit := AuditSecurity(benign)
	if safeAudit.Status != "safe" || safeAudit.HasPickleFiles || safeAudit.HasPythonCode {
		t.Fatalf("expected benign archives and .npz to remain safe, got %+v", safeAudit)
	}
}
