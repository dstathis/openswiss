package email

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"
)

// runFakeSMTPTLS starts a TLS listener that speaks the same canned SMTP
// dialogue as runFakeSMTP, for the implicit-TLS path used on port 465.
//
// The certificate is generated per test and self-signed, so the returned pool
// is the only way to trust it — which is the point: the production code path
// verifies the chain, and the test has to supply its own root rather than
// disable verification.
func runFakeSMTPTLS(t *testing.T) (addrHost, addrPort string, roots *x509.CertPool, body <-chan string, stop func()) {
	t.Helper()

	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	template := x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "smtp.test"},
		DNSNames:     []string{"smtp.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IsCA:         true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)

	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}},
	})
	if err != nil {
		t.Fatalf("tls listen: %v", err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())

	out := make(chan string, 1)
	go acceptOneSMTP(ln, out)

	return host, port, pool, out, func() { ln.Close() }
}

// Port 465 means the connection is TLS from the first byte, with no STARTTLS
// upgrade. This is the branch that send() selects purely on the port number.
func TestSender_SendImplicitTLS_OnPort465(t *testing.T) {
	host, port, roots, body, stop := runFakeSMTPTLS(t)
	defer stop()

	s := &Sender{
		Config: Config{Host: host, Port: port, From: "noreply@example.com"},
		// ServerName must match the certificate, not the 127.0.0.1 dial address.
		tlsConfig: &tls.Config{ServerName: "smtp.test", RootCAs: roots},
	}

	if err := s.sendImplicitTLS(net.JoinHostPort(host, port), "user@example.com", s.buildMessage("user@example.com", "Secure", "Over TLS")); err != nil {
		t.Fatalf("sendImplicitTLS: %v", err)
	}

	got := <-body
	if !strings.Contains(got, "Subject: Secure") {
		t.Errorf("missing subject in delivered message: %q", got)
	}
	if !strings.Contains(got, "Over TLS") {
		t.Errorf("missing body in delivered message: %q", got)
	}
}

// send() picks the transport from the port alone, so a sender configured for
// 465 must go down the implicit-TLS path. Pointing it at a plaintext listener
// proves which branch ran: the TLS handshake cannot complete.
func TestSender_Send_Port465SelectsImplicitTLS(t *testing.T) {
	host, _, _, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{Host: host, Port: "465", From: "noreply@example.com"}}
	err := s.send("user@example.com", "Hi", "Hello")
	if err == nil {
		t.Fatal("expected a TLS failure when port 465 reaches a plaintext server")
	}
	if !strings.Contains(err.Error(), "tls dial") {
		t.Errorf("error = %v, want the tls dial path", err)
	}
}

// An unreachable host must surface as an error rather than being swallowed;
// every caller treats delivery as best-effort and logs this.
func TestSender_SendImplicitTLS_DialFailure(t *testing.T) {
	s := &Sender{Config: Config{Host: "127.0.0.1", Port: "1", From: "noreply@example.com"}}

	err := s.sendImplicitTLS("127.0.0.1:1", "user@example.com", []byte("msg"))
	if err == nil {
		t.Fatal("expected an error dialing a closed port")
	}
	if !strings.Contains(err.Error(), "tls dial") {
		t.Errorf("error = %v, want it to name the failing step", err)
	}
}
