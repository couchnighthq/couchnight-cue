package routes

import (
	"strings"
	"testing"
)

func TestUserPage(t *testing.T) {
	h := newHarness(t)
	for _, who := range []viewer{profileA, accountNoProfl} {
		r := h.do("GET", "/", who, nil)
		if r.status != 200 {
			t.Fatalf("GET / = %d, want 200", r.status)
		}
		if ct := r.header["Content-Type"]; !strings.HasPrefix(ct, "text/html") {
			t.Fatalf("Content-Type = %q, want text/html", ct)
		}
		for _, want := range []string{"<!DOCTYPE html>", "What Cue can do", "<title>Cue</title>"} {
			if !strings.Contains(r.raw, want) {
				t.Fatalf("page has no %q", want)
			}
		}
	}
}
