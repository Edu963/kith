package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestVersionAndUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := run([]string{"version"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "kith") {
		t.Fatalf("version: %d %q", code, out.String())
	}
	if code := run([]string{"bogus"}, &out, &errb); code != 2 {
		t.Fatalf("bogus command exit = %d", code)
	}
}

func TestConfigCheck(t *testing.T) {
	t.Setenv("KITH_MATRIX_PASSWORD", "x")
	t.Setenv("KITH_PICKLE_KEY", "y")
	var out, errb bytes.Buffer
	if code := run([]string{"config", "check", "-config", "../../examples/kith.yaml"}, &out, &errb); code != 0 {
		t.Fatalf("config check: %d %s", code, errb.String())
	}
	if code := run([]string{"config", "check", "-config", "/nonexistent.yaml"}, &out, &errb); code != 1 {
		t.Fatalf("missing config exit = %d", code)
	}
	out.Reset()
	if code := run([]string{"config", "env"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "ANTHROPIC_API_KEY") {
		t.Fatalf("config env: %d %s", code, out.String())
	}
}
