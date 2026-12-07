package redis

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	miniredisserver "github.com/alicebob/miniredis/v2/server"
	"github.com/amlun/linda/backend"
	"github.com/gomodule/redigo/redis"
)

var (
	_ backend.Broker        = (*Broker)(nil)
	_ backend.ContextBroker = (*Broker)(nil)
	_ backend.Saver         = (*Saver)(nil)
	_ backend.ContextSaver  = (*Saver)(nil)
)

func TestContextMethodsRejectCancelledOrNilContext(t *testing.T) {
	broker, server := newRedisTestBroker(t)
	saver := &Saver{}
	if err := saver.Connect(redisTestURL(server), time.Second); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { saver.Close() })
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	for _, ctx := range []context.Context{cancelled, nil} {
		for name, call := range map[string]func() error{
			"push":   func() error { return broker.PushContext(ctx, "queue", "id") },
			"later":  func() error { return broker.LaterContext(ctx, "queue", "id", 0) },
			"put":    func() error { return saver.PutContext(ctx, redisTestJob()) },
			"get":    func() error { _, err := saver.GetContext(ctx, "id"); return err },
			"delete": func() error { return saver.DeleteContext(ctx, "id") },
			"stats":  func() error { _, err := broker.QueueStats(ctx, "queue"); return err },
			"cancel": func() error { _, err := broker.Cancel(ctx, "queue", "id"); return err },
		} {
			t.Run(name, func(t *testing.T) {
				before := server.CommandCount()
				err := call()
				if err == nil || ctx != nil && !errors.Is(err, context.Canceled) {
					t.Fatalf("context operation error = %v", err)
				}
				if got := server.CommandCount() - before; got != 0 {
					t.Fatalf("rejected context sent %d Redis commands", got)
				}
			})
		}
	}
}

func TestContextSaverMissingErrorPreservesLegacyAPI(t *testing.T) {
	saver, _ := newRedisTestSaver(t)
	if _, err := saver.Get("missing"); err != redis.ErrNil {
		t.Fatalf("legacy Get error = %v; want exactly redis.ErrNil", err)
	}
	if _, err := saver.GetContext(context.Background(), "missing"); !errors.Is(err, backend.ErrJobNotFound) || !errors.Is(err, redis.ErrNil) {
		t.Fatalf("GetContext missing error = %v", err)
	}
}

func TestContextCancellationInterruptsTLSHandshakeAndPoolRecovers(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		t.Run(map[bool]string{false: "cancel", true: "deadline"}[deadline], func(t *testing.T) {
			rawURL, clientConfig, started, disconnected := newStalledRedisTLSServer(t)
			pool := &redis.Pool{MaxIdle: 1, DialContext: newRedisDialer(rawURL, 2*time.Second, redis.DialTLSConfig(clientConfig))}
			t.Cleanup(func() { pool.Close() })
			var ctx context.Context
			var cancel context.CancelFunc
			if deadline {
				ctx, cancel = context.WithTimeout(context.Background(), 100*time.Millisecond)
			} else {
				ctx, cancel = context.WithCancel(context.Background())
			}
			defer cancel()
			result := make(chan error, 1)
			go func() {
				conn, err := getRedisConnectionContext(ctx, pool)
				if conn != nil {
					conn.Close()
				}
				result <- err
			}()
			select {
			case <-started:
			case <-time.After(2 * time.Second):
				t.Fatal("TLS connection did not start")
			}
			if !deadline {
				cancel()
			}
			<-ctx.Done()
			select {
			case err := <-result:
				if !errors.Is(err, ctx.Err()) {
					t.Fatalf("TLS dial error = %v; want %v", err, ctx.Err())
				}
			case <-time.After(500 * time.Millisecond):
				t.Fatal("context cancellation did not interrupt TLS handshake")
			}
			select {
			case <-disconnected:
			case <-time.After(500 * time.Millisecond):
				t.Fatal("cancelled TLS connection remained open")
			}
			// A fresh, fully verified TLS connection must work after the cancelled
			// dial. Cancelling its acquisition context must leave the handed-off
			// connection usable, including after it returns to the same pool.
			for range 2 {
				retryCtx, retryCancel := context.WithCancel(context.Background())
				conn, err := getRedisConnectionContext(retryCtx, pool)
				retryCancel()
				if err != nil {
					t.Fatalf("pool did not recover after TLS cancellation: %v", err)
				}
				pong, err := redis.String(redis.DoContext(conn, context.Background(), "PING"))
				conn.Close()
				if err != nil || pong != "PONG" {
					t.Fatalf("recovered TLS PING = %q, %v", pong, err)
				}
			}
		})
	}
}

// newStalledRedisTLSServer accepts the first connection without responding to its
// ClientHello. Later connections complete TLS and answer PING using a test-only CA.
func newStalledRedisTLSServer(t *testing.T) (string, *tls.Config, <-chan struct{}, <-chan struct{}) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	certificate, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(certificate)
	clientConfig := &tls.Config{RootCAs: roots}
	serverConfig := &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
	server := miniredisserver.NewServerConn()
	if err := server.Register("PING", func(peer *miniredisserver.Peer, _ string, _ []string) { peer.WriteInline("PONG") }); err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		server.Close()
		t.Fatal(err)
	}
	started, disconnected, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var stalled net.Conn
	go func() {
		defer close(stopped)
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			if stalled == nil {
				stalled = conn
				go func() {
					defer close(disconnected)
					defer conn.Close()
					if _, err := io.ReadFull(conn, make([]byte, 5)); err != nil {
						return
					}
					close(started)
					_, _ = io.Copy(io.Discard, conn)
				}()
				continue
			}
			server.ServeConn(tls.Server(conn, serverConfig))
		}
	}()
	t.Cleanup(func() {
		listener.Close()
		<-stopped
		if stalled != nil {
			stalled.Close()
			<-disconnected
		}
		server.Close()
	})
	return "rediss://" + listener.Addr().String(), clientConfig, started, disconnected
}

func TestContextCancellationInterruptsRedisRead(t *testing.T) {
	saver, server := newRedisTestSaver(t)
	started := make(chan struct{}, 1)
	server.Server().SetPreHook(func(_ *miniredisserver.Peer, command string, _ ...string) bool {
		if strings.EqualFold(command, "GET") {
			select {
			case started <- struct{}{}:
			default:
			}
			return true // Simulate a server that never replies.
		}
		return false
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	result := make(chan error, 1)
	go func() { _, err := saver.GetContext(ctx, "id"); result <- err }()
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("Redis GET did not start")
	}
	cancel()
	select {
	case err := <-result:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("GetContext cancellation error = %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("cancellation did not interrupt Redis GET")
	}
	server.Server().SetPreHook(nil)
	if err := saver.PutContext(context.Background(), redisTestJob()); err != nil {
		t.Fatalf("pool unusable after cancellation: %v", err)
	}
}
