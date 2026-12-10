package email

import (
	"bufio"
	"net"
	"strings"
	"testing"
)

// runFakeSMTP starts a minimal SMTP server on a random localhost port that
// accepts a single client and echoes the canned responses needed for
// smtp.SendMail to complete (no auth, no STARTTLS). It records the message
// body and signals on a channel when the conversation finishes.
func runFakeSMTP(t *testing.T) (addrHost, addrPort string, body <-chan string, stop func()) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	host, port, _ := net.SplitHostPort(ln.Addr().String())
	out := make(chan string, 1)
	go acceptOneSMTP(ln, out)
	return host, port, out, func() { ln.Close() }
}

// acceptOneSMTP serves a single SMTP conversation on ln. Shared by the plain
// and TLS listeners so both speak an identical dialogue.
func acceptOneSMTP(ln net.Listener, out chan<- string) {
	{
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		w := bufio.NewWriter(conn)
		r := bufio.NewReader(conn)
		w.WriteString("220 fake.local ESMTP\r\n")
		w.Flush()
		var collected strings.Builder
		inData := false
		for {
			line, err := r.ReadString('\n')
			if err != nil {
				break
			}
			trimmed := strings.TrimRight(line, "\r\n")
			if inData {
				if trimmed == "." {
					w.WriteString("250 2.0.0 Ok\r\n")
					w.Flush()
					inData = false
					out <- collected.String()
					continue
				}
				collected.WriteString(line)
				continue
			}
			upper := strings.ToUpper(trimmed)
			switch {
			case strings.HasPrefix(upper, "EHLO"), strings.HasPrefix(upper, "HELO"):
				// Advertise no extensions so smtp.SendMail does not try STARTTLS.
				w.WriteString("250 fake.local\r\n")
			case strings.HasPrefix(upper, "MAIL FROM"):
				w.WriteString("250 2.1.0 OK\r\n")
			case strings.HasPrefix(upper, "RCPT TO"):
				w.WriteString("250 2.1.5 OK\r\n")
			case upper == "DATA":
				w.WriteString("354 End data with <CR><LF>.<CR><LF>\r\n")
				inData = true
			case upper == "QUIT":
				w.WriteString("221 Bye\r\n")
				w.Flush()
				return
			default:
				w.WriteString("250 OK\r\n")
			}
			w.Flush()
		}
	}
}

func TestSender_SendSTARTTLS_NoAuth(t *testing.T) {
	host, port, body, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{
		Host: host,
		Port: port,
		From: "noreply@example.com",
	}}
	err := s.send("user@example.com", "Hi", "Hello world")
	if err != nil {
		t.Fatalf("send: %v", err)
	}
	got := <-body
	if !strings.Contains(got, "Subject: Hi") {
		t.Errorf("missing Subject in body: %q", got)
	}
	if !strings.Contains(got, "To: user@example.com") {
		t.Errorf("missing To in body: %q", got)
	}
	if !strings.Contains(got, "Hello world") {
		t.Errorf("missing body content: %q", got)
	}
}

func TestSender_SendPasswordReset_RoutesThrough(t *testing.T) {
	host, port, body, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{
		Host: host,
		Port: port,
		From: "noreply@example.com",
	}}
	err := s.SendPasswordReset("user@example.com", "https://example.com/reset?token=abc")
	if err != nil {
		t.Fatalf("SendPasswordReset: %v", err)
	}
	got := <-body
	if !strings.Contains(got, "Password Reset") {
		t.Errorf("expected reset subject in body, got %q", got)
	}
	if !strings.Contains(got, "https://example.com/reset?token=abc") {
		t.Errorf("expected reset URL in body, got %q", got)
	}
}

func TestSender_BuildMessage_Format(t *testing.T) {
	s := &Sender{Config: Config{From: "n@example.com"}}
	msg := s.buildMessage("u@example.com", "S", "B")
	str := string(msg)
	if !strings.HasPrefix(str, "From: n@example.com\r\n") {
		t.Errorf("expected From first, got %q", str)
	}
	// Body separator: blank \r\n line
	if !strings.Contains(str, "\r\n\r\nB") {
		t.Errorf("expected blank line before body, got %q", str)
	}
	if !strings.Contains(str, "MIME-Version: 1.0") {
		t.Error("expected MIME-Version header")
	}
	if !strings.Contains(str, "Content-Type: text/plain; charset=\"utf-8\"") {
		t.Error("expected Content-Type header")
	}
}

func TestSender_SendStaffGranted_Content(t *testing.T) {
	host, port, body, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{Host: host, Port: port, From: "noreply@example.com"}}
	err := s.SendStaffGranted("judge@example.com", "Dana", "judge", "Friday Night Swiss",
		"https://openswiss.test/tournaments/7")
	if err != nil {
		t.Fatalf("SendStaffGranted: %v", err)
	}

	got := <-body
	for _, want := range []string{
		"To: judge@example.com",
		"Added as judge for Friday Night Swiss",
		"Dana",
		"https://openswiss.test/tournaments/7",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("message is missing %q:\n%s", want, got)
		}
	}
}

func TestSender_SendEmailVerification_Content(t *testing.T) {
	host, port, body, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{Host: host, Port: port, From: "noreply@example.com"}}
	err := s.SendEmailVerification("new@example.com", "https://openswiss.test/verify-email?token=xyz")
	if err != nil {
		t.Fatalf("SendEmailVerification: %v", err)
	}

	got := <-body
	for _, want := range []string{
		"To: new@example.com",
		"Confirm your email",
		"https://openswiss.test/verify-email?token=xyz",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("message is missing %q:\n%s", want, got)
		}
	}
}

// Authentication is attempted only when a user is configured; an anonymous
// relay (the common self-hosted case) must not get a PLAIN AUTH it rejects.
func TestSender_SendSTARTTLS_WithUserAttemptsAuth(t *testing.T) {
	host, port, _, stop := runFakeSMTP(t)
	defer stop()

	s := &Sender{Config: Config{
		Host: host, Port: port, From: "noreply@example.com",
		User: "mailer", Password: "secret",
	}}
	// The fake server advertises no AUTH extension, so net/smtp refuses to
	// send credentials over an unencrypted link. The error proves the auth
	// branch was taken rather than skipped.
	err := s.send("user@example.com", "Hi", "Hello")
	if err == nil {
		t.Fatal("expected an auth-related failure against a server with no AUTH support")
	}
}
