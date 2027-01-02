package execclient

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/dac-plane/dac-plane/adapters/codex/execclient/exectest"
)

func TestSnapshotWalksTheWorkspaceAndSkipsToolDirectories(t *testing.T) {
	endpoint := exectest.New(t, "token", map[string]string{
		"/workspace/a.txt":        "hello",
		"/workspace/sub/b.txt":    "world",
		"/workspace/.git/config":  "skipped",
		"/workspace/.codex/state": "skipped",
	}).URL
	client, err := Dial(context.Background(), endpoint, "token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	files, err := client.Snapshot(context.Background(), "/workspace")
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 2 {
		t.Fatalf("files = %+v", files)
	}
	want := "sha256:2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if files["a.txt"].Digest != want || files["a.txt"].Size != 5 || files["sub/b.txt"].Size != 5 {
		t.Fatalf("files = %+v", files)
	}
}

func TestDialRefusesTheWrongToken(t *testing.T) {
	endpoint := exectest.New(t, "token", nil).URL
	if _, err := Dial(context.Background(), endpoint, "wrong"); err == nil {
		t.Fatal("wrong token connected")
	}
}

func TestReadFileReportsAMissingFile(t *testing.T) {
	endpoint := exectest.New(t, "token", nil).URL
	client, err := Dial(context.Background(), endpoint, "token")
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	if _, err := client.ReadFile(context.Background(), "/workspace/none"); err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("err = %v", err)
	}
}

// A Kubernetes Service refuses connections until kube-proxy has its endpoint.
func TestDialOutlastsARefusedConnection(t *testing.T) {
	target, err := url.Parse(strings.Replace(exectest.New(t, "token", nil).URL, "ws", "http", 1))
	if err != nil {
		t.Fatal(err)
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	_ = listener.Close()
	service := &http.Server{Addr: address, Handler: httputil.NewSingleHostReverseProxy(target)}
	t.Cleanup(func() { _ = service.Close() })
	time.AfterFunc(300*time.Millisecond, func() { _ = service.ListenAndServe() })
	client, err := Dial(t.Context(), "ws://"+address, "token")
	if err != nil {
		t.Fatal(err)
	}
	_ = client.Close()
}

func TestReconnectingReplacesAHungConnection(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start, dials := time.Now(), 0
		ours, theirs := net.Pipe()
		defer ours.Close()
		defer theirs.Close()
		conn, err := reconnecting(func(ctx context.Context, _, _ string) (net.Conn, error) {
			if dials++; dials > 1 {
				return ours, nil
			}
			ctx, cancel := context.WithTimeout(ctx, connectTimeout)
			defer cancel()
			<-ctx.Done()
			return nil, ctx.Err()
		})(t.Context(), "tcp", "exec:8080")
		if err != nil || conn != ours || dials != 2 || time.Since(start) != connectTimeout+connectPause {
			t.Fatalf("conn=%v err=%v dials=%d after %v", conn, err, dials, time.Since(start))
		}
	})
}

func TestReconnectingGivesUpOnAnEnvironmentThatNeverAnswers(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		_, err := reconnecting(func(context.Context, string, string) (net.Conn, error) { return nil, syscall.ECONNREFUSED })(t.Context(), "tcp", "exec:8080")
		if !errors.Is(err, syscall.ECONNREFUSED) || time.Since(start) != connectWindow {
			t.Fatalf("err=%v after %v", err, time.Since(start))
		}
	})
}
