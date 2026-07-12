package tasks

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	v1 "github.com/garethgeorge/backrest/gen/go/v1"
)

func TestBackupPreparationBlockingRequest(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer secret" {
			t.Errorf("Authorization = %q", got)
		}
		body, _ := io.ReadAll(r.Body)
		if got := string(body); got != `{"plan":"photos"}` {
			t.Errorf("body = %q", got)
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	p := newBackupPreparation(&v1.HttpBackupPreparation{Start: &v1.HttpBackupPreparation_Request{
		Url: server.URL, BodyTemplate: `{"plan":"{{ .Plan.Id }}"}`, Headers: map[string]string{"Authorization": "Bearer secret"},
	}}, struct{ Plan *v1.Plan }{Plan: &v1.Plan{Id: "photos"}})
	if err := p.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestBackupPreparationPolling(t *testing.T) {
	oldInterval := preparationPollInterval
	preparationPollInterval = time.Millisecond
	defer func() { preparationPollInterval = oldInterval }()
	var polls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			w.WriteHeader(http.StatusAccepted)
			return
		}
		if polls.Add(1) < 3 {
			w.WriteHeader(http.StatusAccepted)
		} else {
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer server.Close()
	p := newBackupPreparation(&v1.HttpBackupPreparation{
		Mode:  v1.HttpBackupPreparation_MODE_POLL,
		Start: &v1.HttpBackupPreparation_Request{Url: server.URL + "/start"},
		Poll:  &v1.HttpBackupPreparation_Request{Url: server.URL + "/status", Method: v1.HttpBackupPreparation_METHOD_GET},
	}, nil)
	if err := p.prepare(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := polls.Load(); got != 3 {
		t.Fatalf("poll count = %d", got)
	}
}

func TestBackupPreparationCancellation(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-r.Context().Done() }))
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := newBackupPreparation(&v1.HttpBackupPreparation{Start: &v1.HttpBackupPreparation_Request{Url: server.URL}}, nil)
	if err := p.prepare(ctx); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("prepare error = %v", err)
	}
}

func TestBackupPreparationCleanup(t *testing.T) {
	called := make(chan struct{}, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { called <- struct{}{}; w.WriteHeader(http.StatusOK) }))
	defer server.Close()
	p := newBackupPreparation(&v1.HttpBackupPreparation{End: &v1.HttpBackupPreparation_Request{Url: server.URL}}, nil)
	if err := p.cleanup(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-called:
	default:
		t.Fatal("cleanup endpoint was not called")
	}
}

func TestBackupPreparationRejectsPollFailure(t *testing.T) {
	oldInterval := preparationPollInterval
	preparationPollInterval = time.Millisecond
	defer func() { preparationPollInterval = oldInterval }()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			w.WriteHeader(http.StatusOK)
			return
		}
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	p := newBackupPreparation(&v1.HttpBackupPreparation{Mode: v1.HttpBackupPreparation_MODE_POLL,
		Start: &v1.HttpBackupPreparation_Request{Url: server.URL + "/start"}, Poll: &v1.HttpBackupPreparation_Request{Url: server.URL + "/status"}}, nil)
	if err := p.prepare(context.Background()); err == nil || !strings.Contains(err.Error(), "not ready") {
		t.Fatalf("prepare error = %v", err)
	}
}
