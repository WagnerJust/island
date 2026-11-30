package httpfwd

import (
	"crypto/x509"
	"os"
	"strings"
	"testing"
	"time"
)

func writeFile(p, v string) error { return os.WriteFile(p, []byte(v), 0o600) }

func verify(t *testing.T, caPEM, leafPEM []byte, name string) error {
	t.Helper()
	leaf, err := ParseCert(leafPEM)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := ParseCert(caPEM)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	_, err = leaf.Verify(x509.VerifyOptions{DNSName: name, Roots: roots, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	return err
}

func TestCAIsConstrainedToItsHost(t *testing.T) {
	now := time.Now()
	ca, key, err := NewCA("api.test", now)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := ParseCert(ca)
	if !c.IsCA || !c.MaxPathLenZero || !c.PermittedDNSDomainsCritical {
		t.Errorf("CA flags: IsCA %v MaxPathLenZero %v critical %v", c.IsCA, c.MaxPathLenZero, c.PermittedDNSDomainsCritical)
	}
	good, _, err := IssueLeaf(ca, key, "api.test", now)
	if err != nil {
		t.Fatal(err)
	}
	if err := verify(t, ca, good, "api.test"); err != nil {
		t.Errorf("own host: %v", err)
	}
	// Signing for anything else works, but nothing that checks name
	// constraints accepts it.
	for _, other := range []string{"example.com", "test", "10.0.0.1"} {
		bad, _, err := IssueLeaf(ca, key, other, now)
		if err != nil {
			t.Fatal(err)
		}
		if err := verify(t, ca, bad, other); err == nil {
			t.Errorf("CA for api.test vouched for %s", other)
		}
	}
}

func TestIPCA(t *testing.T) {
	now := time.Now()
	ca, key, err := NewCA("100.64.0.7", now)
	if err != nil {
		t.Fatal(err)
	}
	good, _, _ := IssueLeaf(ca, key, "100.64.0.7", now)
	if err := verify(t, ca, good, "100.64.0.7"); err != nil {
		t.Errorf("own address: %v", err)
	}
	for _, other := range []string{"100.64.0.8", "api.test"} {
		bad, _, _ := IssueLeaf(ca, key, other, now)
		if err := verify(t, ca, bad, other); err == nil {
			t.Errorf("CA for 100.64.0.7 vouched for %s", other)
		}
	}
}

func TestLeafValid(t *testing.T) {
	now := time.Now()
	ca, key, _ := NewCA("api.test", now)
	leaf, _, _ := IssueLeaf(ca, key, "api.test", now)
	if err := LeafValid(leaf, ca, "api.test", now); err != nil {
		t.Errorf("fresh leaf: %v", err)
	}
	if err := LeafValid(leaf, ca, "api.test", now.Add(leafLife-Renew/2)); err == nil {
		t.Error("a leaf inside the renewal window was kept")
	}
	if err := LeafValid(leaf, ca, "other.test", now); err == nil {
		t.Error("a leaf for another host was kept")
	}
	other, _, _ := NewCA("api.test", now)
	if err := LeafValid(leaf, other, "api.test", now); err == nil {
		t.Error("a leaf from another CA was kept")
	}
	if Fingerprint(leaf) == "" || Fingerprint(leaf) == Fingerprint(ca) {
		t.Error("fingerprints")
	}
}

func TestBinaryMissing(t *testing.T) {
	if _, _, err := Binary("no-such-arch"); err == nil || !strings.Contains(err.Error(), "just build") {
		t.Errorf("got %v", err)
	}
}
