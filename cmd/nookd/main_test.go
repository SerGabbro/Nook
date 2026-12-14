package main

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestProbe(t *testing.T) {
	status := http.StatusOK
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/healthz" {
			t.Errorf("probed %s", r.URL.Path)
		}
		w.WriteHeader(status)
	}))
	if err := probe(srv.URL + "/healthz"); err != nil {
		t.Errorf("healthy server: %v", err)
	}
	status = http.StatusServiceUnavailable
	if err := probe(srv.URL + "/healthz"); err == nil {
		t.Error("unhealthy server reported healthy")
	}
	srv.Close()
	if err := probe(srv.URL + "/healthz"); err == nil {
		t.Error("stopped server reported healthy")
	}
}
