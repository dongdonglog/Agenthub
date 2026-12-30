package main

import (
	"os"
	"testing"
)

func TestCallHonorsToolPolicy(t *testing.T) {
	u, calls := testUpstream(t)
	s := &server{upstreams: []*upstream{u}, allow: splitSet("demo__other")}
	got, err := s.call([]byte(`{"name":"demo__echo","arguments":{}}`))
	if err != nil || got.(map[string]any)["isError"] != true {
		t.Fatalf("expected policy rejection, got %v, %v", got, err)
	}
	if _, err := os.Stat(calls); !os.IsNotExist(err) {
		t.Fatal("disallowed call reached upstream")
	}
}

func TestToolPolicy(t *testing.T) {
	s := &server{allow: map[string]bool{"prom_query": true}, deny: map[string]bool{}}
	if !s.toolAllowed("prom_query") || s.toolAllowed("loki_query") {
		t.Fatal("allowlist not enforced")
	}
	s = &server{allow: map[string]bool{}, deny: map[string]bool{"k8s_get": true}}
	if s.toolAllowed("k8s_get") || !s.toolAllowed("prom_query") {
		t.Fatal("denylist not enforced")
	}
}
