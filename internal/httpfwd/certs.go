package httpfwd

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"time"
)

// Certificates.
//
// Each http route host has its own CA. Its key stays on the host, in the
// state dir, and never enters a container: the host signs one leaf for the
// host name, and only the leaf and its key go to the forwarder. The CA is
// name-constrained to that one host (and excludes every IP address, or for
// an IP route every name), so even a stolen CA key could vouch for nothing
// else, should the CA ever be trusted outside the island by mistake. One
// CA per host, rather than one per island, means adding a route never
// changes the CA another route's sessions already trust.

const (
	caLife   = 10 * 365 * 24 * time.Hour
	leafLife = 397 * 24 * time.Hour // within every client's cap on a server certificate's life
	// Renew is how close to expiry a leaf is replaced.
	Renew = 30 * 24 * time.Hour
)

func serial() (*big.Int, error) {
	return rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
}

func pemBlock(kind string, der []byte) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: kind, Bytes: der})
}

func newKey() (*ecdsa.PrivateKey, []byte, error) {
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	der, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		return nil, nil, err
	}
	return k, pemBlock("PRIVATE KEY", der), nil
}

// NewCA makes the CA for one route host, as PEM.
func NewCA(host string, now time.Time) (certPEM, keyPEM []byte, err error) {
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, nil, err
	}
	t := &x509.Certificate{
		SerialNumber:                sn,
		Subject:                     pkix.Name{CommonName: "island http route CA for " + host},
		NotBefore:                   now.Add(-time.Hour),
		NotAfter:                    now.Add(caLife),
		IsCA:                        true,
		BasicConstraintsValid:       true,
		MaxPathLenZero:              true,
		KeyUsage:                    x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
		PermittedDNSDomainsCritical: true,
	}
	_, all4, _ := net.ParseCIDR("0.0.0.0/0")
	_, all6, _ := net.ParseCIDR("::/0")
	if ip := net.ParseIP(host); ip != nil {
		bits := 8 * len(ip.To4())
		if bits == 0 {
			bits = 128
		}
		t.PermittedIPRanges = []*net.IPNet{{IP: ip, Mask: net.CIDRMask(bits, bits)}}
		t.PermittedDNSDomains = []string{"island.invalid"} // a name no leaf carries: no names at all
	} else {
		t.PermittedDNSDomains = []string{host}
		t.ExcludedIPRanges = []*net.IPNet{all4, all6}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, t, &key.PublicKey, key)
	if err != nil {
		return nil, nil, err
	}
	return pemBlock("CERTIFICATE", der), keyPEM, nil
}

// IssueLeaf signs a server certificate for host with the CA.
func IssueLeaf(caCertPEM, caKeyPEM []byte, host string, now time.Time) (certPEM, keyPEM []byte, err error) {
	ca, err := ParseCert(caCertPEM)
	if err != nil {
		return nil, nil, err
	}
	b, _ := pem.Decode(caKeyPEM)
	if b == nil {
		return nil, nil, errors.New("CA key: no PEM block")
	}
	caKey, err := x509.ParsePKCS8PrivateKey(b.Bytes)
	if err != nil {
		return nil, nil, fmt.Errorf("CA key: %w", err)
	}
	key, keyPEM, err := newKey()
	if err != nil {
		return nil, nil, err
	}
	sn, err := serial()
	if err != nil {
		return nil, nil, err
	}
	end := now.Add(leafLife)
	if end.After(ca.NotAfter) {
		end = ca.NotAfter
	}
	t := &x509.Certificate{
		SerialNumber:          sn,
		Subject:               pkix.Name{CommonName: host},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              end,
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
	}
	if ip := net.ParseIP(host); ip != nil {
		t.IPAddresses = []net.IP{ip}
	} else {
		t.DNSNames = []string{host}
	}
	der, err := x509.CreateCertificate(rand.Reader, t, ca, &key.PublicKey, caKey)
	if err != nil {
		return nil, nil, err
	}
	return pemBlock("CERTIFICATE", der), keyPEM, nil
}

// ParseCert reads the first certificate in PEM.
func ParseCert(certPEM []byte) (*x509.Certificate, error) {
	b, _ := pem.Decode(certPEM)
	if b == nil || b.Type != "CERTIFICATE" {
		return nil, errors.New("no PEM certificate")
	}
	return x509.ParseCertificate(b.Bytes)
}

// LeafValid reports whether leaf chains to ca for host and stays valid for
// longer than Renew from now: whether a stored leaf can be kept.
func LeafValid(leafPEM, caPEM []byte, host string, now time.Time) error {
	leaf, err := ParseCert(leafPEM)
	if err != nil {
		return err
	}
	ca, err := ParseCert(caPEM)
	if err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AddCert(ca)
	if _, err := leaf.Verify(x509.VerifyOptions{DNSName: host, Roots: roots, CurrentTime: now.Add(Renew),
		KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}}); err != nil {
		return err
	}
	return nil
}

// Fingerprint is a certificate's SHA-256, shortened: enough to tell two
// apart in a label.
func Fingerprint(certPEM []byte) string {
	b, _ := pem.Decode(certPEM)
	if b == nil {
		return ""
	}
	h := sha256.Sum256(b.Bytes)
	return hex.EncodeToString(h[:8])
}
