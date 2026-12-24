package mylego

import (
	"path/filepath"
	"testing"
)

func TestCertificateLookup(t *testing.T) {
	t.Setenv("XRAY_LOCATION_CONFIG", t.TempDir())
	first, err := New(&CertConfig{})
	if err != nil {
		t.Fatal(err)
	}
	storage := NewCertificatesStorage(first.getPath())
	storage.CreateRootFolder()
	t.Setenv("XRAY_LOCATION_CONFIG", t.TempDir())
	if _, err := New(&CertConfig{}); err != nil {
		t.Fatal(err)
	}
	for _, domain := range []string{"*.example.org", "example.org"} {
		for _, ext := range []string{".crt", ".key"} {
			if err := storage.WriteFile(domain, ext, []byte("test")); err != nil {
				t.Fatal(err)
			}
		}
		cert, key, err := first.checkCertFile(domain)
		if err != nil || cert != filepath.Clean(storage.GetFileName(domain, ".crt")) || key != storage.GetFileName(domain, ".key") {
			t.Fatalf("%s: %s %s %v", domain, cert, key, err)
		}
	}
}
