package grpc

import (
	"context"
	"crypto/tls"
	"encoding/pem"
	"net"
	"net/http/httptest"
	"os"
	"runtime"
	"testing"
	"time"

	xnet "github.com/xtls/xray-core/common/net"
	"github.com/xtls/xray-core/transport/internet"
	"github.com/xtls/xray-core/transport/internet/grpc/encoding"
	xtls "github.com/xtls/xray-core/transport/internet/tls"
	g "google.golang.org/grpc"
	"google.golang.org/grpc/connectivity"
	"google.golang.org/grpc/credentials"
)

// Stand-alone lab only. Break a loopback HTTP/2 link after each short probe,
// keeping the same grpc.ClientConn and parent context across reconnects.
type trackedListener struct {
	net.Listener
	accepted chan net.Conn
}

func (l *trackedListener) Accept() (net.Conn, error) {
	c, e := l.Listener.Accept()
	if e == nil {
		l.accepted <- c
	}
	return c, e
}

func snapshotLab() (int, int64) {
	runtime.GC()
	runtime.GC()
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	return runtime.NumGoroutine(), int64(stats.HeapAlloc)
}

func TestStreamRetentionLab(t *testing.T) {
	if testing.Short() {
		t.Skip("loopback reconnect experiment")
	}
	const n = 300
	lis, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	tracked := &trackedListener{lis, make(chan net.Conn, n+10)}
	s := &lifetimeServer{finished: make(chan struct{}, n+10)}
	var opts []g.ServerOption
	var tlsSettings *xtls.Config
	if os.Getenv("XRAY_LAB_TLS") == "1" {
		tmp := httptest.NewTLSServer(nil)
		cert := tmp.TLS.Certificates[0]
		tmp.Close()
		rootCert := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert.Certificate[0]})
		tlsSettings = &xtls.Config{
			ServerName: "example.com", DisableSystemRoot: true,
			Fingerprint: "firefox", NextProtocol: []string{"h2"},
			Certificate: []*xtls.Certificate{{Usage: xtls.Certificate_AUTHORITY_VERIFY, Certificate: rootCert}},
		}
		opts = append(opts, g.Creds(credentials.NewTLS(&tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2"}})))
	}
	server := g.NewServer(opts...)
	defer server.Stop()
	encoding.RegisterGRPCServiceServerX(server, s, "lifetime", "Tun", "TunMulti")
	go server.Serve(tracked)
	dest := xnet.DestinationFromAddr(lis.Addr())
	cfg := &internet.MemoryStreamConfig{ProtocolName: "grpc", ProtocolSettings: &Config{ServiceName: "lifetime", MultiMode: true}}
	if tlsSettings != nil {
		cfg.SecuritySettings = tlsSettings
		cfg.SecurityType = "tls"
	}
	root, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	transport, err := NewDialer(root, cfg)
	if err != nil {
		t.Fatal(err)
	}
	d := transport.(*dialer)
	defer d.Close()
	cc, err := d.getGrpcClient(root, dest)
	if err != nil {
		t.Fatal(err)
	}
	probe := func() {
		t.Helper()
		cc.Connect()
		for state := cc.GetState(); state != connectivity.Ready; state = cc.GetState() {
			if state == connectivity.Idle {
				cc.Connect()
			}
			if state == connectivity.TransientFailure {
				t.Fatal("transport connection failed")
			}
			if !cc.WaitForStateChange(root, state) {
				t.Fatal(root.Err())
			}
		}
		c, e := d.Dial(root, dest)
		if e != nil {
			t.Fatal(e)
		}
		lifetimeRoundTrip(t, c, "ping")
		if e = c.Close(); e != nil {
			t.Fatal(e)
		}
		select {
		case tcp := <-tracked.accepted:
			_ = tcp.Close()
		case <-time.After(2 * time.Second):
			t.Fatal("no transport accepted")
		}
		select {
		case <-s.finished:
		case <-time.After(2 * time.Second):
			t.Fatal("server still active after TCP break")
		}
		if cc.GetState() == connectivity.Ready && !cc.WaitForStateChange(root, connectivity.Ready) {
			t.Fatal(root.Err())
		}
	}
	for i := 0; i < 5; i++ {
		probe()
	}
	gr0, h0 := snapshotLab()
	for i := 1; i <= n; i++ {
		probe()
		if i%100 == 0 {
			gr, heap := snapshotLab()
			t.Logf("samples=%d goroutine_delta=%d heap_delta_KiB=%d", i, gr-gr0, (heap-h0)/1024)
		}
	}
	time.Sleep(250 * time.Millisecond)
	gr1, h1 := snapshotLab()
	t.Logf("final samples=%d goroutine_delta=%d heap_delta_KiB=%d", n, gr1-gr0, (h1-h0)/1024)
	if root.Err() != nil {
		t.Fatal(root.Err())
	}
	cancel()
	time.Sleep(150 * time.Millisecond)
	_, h2 := snapshotLab()
	t.Logf("after parent cancel: heap_delta_KiB=%d", (h2-h0)/1024)
	runtime.KeepAlive(cc)
}
