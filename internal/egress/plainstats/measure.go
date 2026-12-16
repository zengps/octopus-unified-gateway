package plainstats

// Startup measurement. The Go default ClientHello is captured by a loopback
// TLS handshake: the probe connects to 127.0.0.1 and the listener reads the
// bytes before the handshake can continue. The SChannel helper's hello is
// captured the same way when the helper exists; that probe starts the helper
// against 127.0.0.1 and reads what it sends, nothing else.

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"time"

	"github.com/bestruirui/octopus/internal/egress/wire"
)

// probeTimeout bounds one loopback handshake. Both probes fail closed: a
// measurement that does not finish leaves Done=true with Err set.
const probeTimeout = 3 * time.Second

// Measure runs the startup self-captures once. The Go stack is measured
// synchronously so the first status response already carries its fingerprint;
// the SChannel helper is measured in the background because it starts a child
// process, and the page shows the profile template until it finishes.
func Measure(helperPath string) {
	current.goOnce.Do(func() { current.setGoCapture(measureGoHello()) })
	current.helpOnce.Do(func() {
		s := &current
		go func() { s.setHelperCapture(measureHelperHello(helperPath)) }()
	})
}

func measureGoHello() Capture {
	record, err := captureOutgoingHello()
	if err != nil {
		return Capture{Done: true, Err: err.Error()}
	}
	return fingerprintCapture(record)
}

// captureOutgoingHello writes one real crypto/tls handshake to a loopback
// listener and returns the first TLS record. The ALPN and SNI are what the
// plain upstream clients send, so the captured hello differs from theirs only
// in the random and key-share bytes, which neither fingerprint reads.
func captureOutgoingHello() ([]byte, error) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("plainstats: loopback listener: %w", err)
	}
	defer listener.Close()

	records := make(chan recordResult, 1)
	go func() { records <- readClientHelloRecord(listener, probeTimeout) }()

	dialer := net.Dialer{Timeout: probeTimeout}
	raw, err := dialer.Dial("tcp", listener.Addr().String())
	if err != nil {
		return nil, fmt.Errorf("plainstats: loopback dial: %w", err)
	}
	client := tls.Client(raw, &tls.Config{
		ServerName:         "localhost",
		InsecureSkipVerify: true, // the listener never presents a certificate
		NextProtos:         defaultALPN,
	})
	ctx, cancel := context.WithTimeout(context.Background(), probeTimeout)
	// The handshake cannot finish: the listener closes after reading the hello.
	// Its error is expected and says nothing about the capture.
	_ = client.HandshakeContext(ctx)
	cancel()
	_ = client.Close()

	select {
	case result := <-records:
		return result.record, result.err
	case <-time.After(probeTimeout):
		return nil, errors.New("plainstats: loopback hello capture timed out")
	}
}

// measureHelperHello captures the SChannel helper's hello when the helper is
// installed. Every failure is a normal state: the page then shows the profile
// template instead of a fingerprint nobody measured.
func measureHelperHello(helperPath string) Capture {
	if helperPath == "" {
		return Capture{Done: true, Err: "codex helper is not configured"}
	}
	if info, err := os.Stat(helperPath); err != nil || info.IsDir() {
		return Capture{Done: true, Err: "codex helper is not installed"}
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return Capture{Done: true, Err: fmt.Sprintf("plainstats: loopback listener: %v", err)}
	}
	defer listener.Close()

	records := make(chan recordResult, 1)
	go func() { records <- readClientHelloRecord(listener, probeTimeout) }()

	port := listener.Addr().(*net.TCPAddr).Port
	stop, err := startHelperProbe(helperPath, port, probeTimeout)
	if err != nil {
		return Capture{Done: true, Err: err.Error()}
	}
	defer stop()

	select {
	case result := <-records:
		if result.err != nil {
			return Capture{Done: true, Err: result.err.Error()}
		}
		return fingerprintCapture(result.record)
	case <-time.After(probeTimeout):
		return Capture{Done: true, Err: "plainstats: helper hello capture timed out"}
	}
}

func fingerprintCapture(record []byte) Capture {
	fingerprinted, err := wire.FingerprintHello(record)
	if err != nil {
		return Capture{Done: true, Err: err.Error()}
	}
	return Capture{
		Done:      true,
		JA3:       fingerprinted.JA3,
		JA4:       fingerprinted.JA4,
		JA3String: fingerprinted.JA3String,
		ALPN:      fingerprinted.ALPN,
	}
}

type recordResult struct {
	record []byte
	err    error
}

// readClientHelloRecord accepts exactly one connection and returns its first
// TLS record. A probe that never connects ends at the deadline.
func readClientHelloRecord(listener net.Listener, timeout time.Duration) recordResult {
	if tcp, ok := listener.(*net.TCPListener); ok {
		_ = tcp.SetDeadline(time.Now().Add(timeout))
	}
	conn, err := listener.Accept()
	if err != nil {
		return recordResult{err: fmt.Errorf("plainstats: accept loopback probe: %w", err)}
	}
	defer conn.Close()
	_ = conn.SetReadDeadline(time.Now().Add(timeout))

	var header [5]byte
	if _, err := io.ReadFull(conn, header[:]); err != nil {
		return recordResult{err: fmt.Errorf("plainstats: read loopback hello header: %w", err)}
	}
	if header[0] != 22 {
		return recordResult{err: fmt.Errorf("plainstats: loopback probe sent record type %d, want handshake", header[0])}
	}
	length := int(binary.BigEndian.Uint16(header[3:5]))
	if length == 0 || length > 64<<10 {
		return recordResult{err: fmt.Errorf("plainstats: loopback hello record length %d is invalid", length)}
	}
	record := make([]byte, 5+length)
	copy(record, header[:])
	if _, err := io.ReadFull(conn, record[5:]); err != nil {
		return recordResult{err: fmt.Errorf("plainstats: read loopback hello: %w", err)}
	}
	return recordResult{record: record}
}