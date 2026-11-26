package intersvcauth

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/grpc/test/bufconn"
)

// secureTestCreds returns SecurePerRPCCredentials for the echo tests.
func secureTestCreds(t *testing.T) credentials.PerRPCCredentials {
	t.Helper()
	signer, err := NewJWTSigner(validKey)
	if err != nil {
		t.Fatalf("NewJWTSigner: %v", err)
	}
	return SecurePerRPCCredentials(signer, "orders", func(string) string { return "billing" })
}

// authRecorder is a server interceptor that records every RPC that reached the
// server and the authorization value it carried.
type authRecorder struct {
	hits atomic.Int64
	auth atomic.Value // string
}

func (a *authRecorder) unary(ctx context.Context, req any, _ *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
	a.hits.Add(1)
	if md, ok := metadata.FromIncomingContext(ctx); ok {
		if v := md.Get(authMetadataKey); len(v) > 0 {
			a.auth.Store(v[0])
		}
	}
	return handler(ctx, req)
}

func TestSecurePerRPCCredentials_RequiresTransportSecurity_5867(t *testing.T) {
	if !secureTestCreds(t).RequireTransportSecurity() {
		t.Errorf("SecurePerRPCCredentials.RequireTransportSecurity() = false, want true")
	}
}

// As a dial option over an insecure connection the client is never built.
func TestSecurePerRPCCredentials_RefusesInsecureDial_5867(t *testing.T) {
	conn, err := grpc.NewClient("passthrough://bufconn",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithPerRPCCredentials(secureTestCreds(t)),
	)
	if err == nil {
		_ = conn.Close()
		t.Fatalf("grpc.NewClient accepted credentials that require transport security over an insecure connection")
	}
	if !strings.Contains(err.Error(), "transport level security") {
		t.Errorf("error = %v, want gRPC's transport-security refusal", err)
	}
}

// As a call option over an insecure connection the RPC fails and nothing
// reaches the server; the same connection works without the credentials.
func TestSecurePerRPCCredentials_RefusesInsecureCall_5867(t *testing.T) {
	rec := &authRecorder{}
	ts := newTestServer(t, rec.unary, nil)
	conn := ts.dial(t)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var resp string
	payload := "hello"
	err := conn.Invoke(ctx, echoFullUnaryMethod, &payload, &resp,
		grpc.ForceCodec(rawCodec{}), grpc.PerRPCCredentials(secureTestCreds(t)))
	if status.Code(err) != codes.Unauthenticated {
		t.Fatalf("err = %v, want codes.Unauthenticated", err)
	}
	if n := rec.hits.Load(); n != 0 {
		t.Errorf("server saw %d RPC(s), want 0: the token must not travel", n)
	}
	// Positive control: the server is reachable over this connection.
	if _, err := echoUnary(ctx, conn, payload); err != nil {
		t.Fatalf("control RPC: %v", err)
	}
	if n := rec.hits.Load(); n != 1 {
		t.Errorf("control: server saw %d RPC(s), want 1", n)
	}
}

// Over TLS the credentials attach the bearer token as the default ones do.
func TestSecurePerRPCCredentials_SendsTokenOverTLS_5867(t *testing.T) {
	cert, pool := selfSignedCert(t, "billing.test")
	lis := bufconn.Listen(1 << 20)
	rec := &authRecorder{}
	srv := grpc.NewServer(
		grpc.Creds(credentials.NewServerTLSFromCert(&cert)),
		grpc.UnaryInterceptor(rec.unary),
	)
	echo := &echoServer{}
	srv.RegisterService(echoServiceDesc(echo), echo)
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(func() { srv.Stop(); _ = lis.Close() })

	conn, err := grpc.NewClient("passthrough://bufconn",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(credentials.NewTLS(&tls.Config{
			RootCAs: pool, ServerName: "billing.test", MinVersion: tls.VersionTLS12,
		})),
		grpc.WithPerRPCCredentials(secureTestCreds(t)),
	)
	if err != nil {
		t.Fatalf("NewClient: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := echoUnary(ctx, conn, "hello"); err != nil {
		t.Fatalf("RPC: %v", err)
	}
	if got, _ := rec.auth.Load().(string); !strings.HasPrefix(got, bearerPrefix) {
		t.Errorf("authorization = %q, want a %q token", got, bearerPrefix)
	}
}

// selfSignedCert returns a server certificate for name and a pool trusting it.
func selfSignedCert(t *testing.T, name string) (tls.Certificate, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		DNSNames:              []string{name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("ParseCertificate: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}, pool
}
