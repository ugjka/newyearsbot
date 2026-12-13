package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// Go drops ports now and then, like windows/arm: a target it no longer
// knows fails to build, and the panic stops every release after it.
// Ports Go marks broken (freebsd/riscv64) still build, so they count
func TestTargetsAreGoPorts(t *testing.T) {
	gocmd, err := exec.LookPath("go")
	if err != nil {
		t.Skip("no go command")
	}
	out, err := exec.Command(gocmd, "tool", "dist", "list", "-broken").Output()
	if err != nil {
		t.Fatalf("go tool dist list: %v", err)
	}
	ports := make(map[string]bool)
	for _, port := range strings.Fields(string(out)) {
		ports[port] = true
	}
	for _, target := range targets {
		for _, arch := range target.arch {
			if port := target.os + "/" + arch; !ports[port] {
				t.Errorf("%s isn't a Go port anymore", port)
			}
		}
	}
}

// zip gets -1 as an option, not as its own name (Args[0])
func TestZipCommandArgs(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the fake zip is a shell script")
	}
	dir := t.TempDir()
	got := filepath.Join(dir, "args")
	fake := "#!/bin/sh\nprintf '%s\\n' \"$@\" > '" + got + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "zip"), []byte(fake), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	if err := zipCommand("newyearsbot_linux_amd64.zip", "newyearsbot").Run(); err != nil {
		t.Fatal(err)
	}
	args, err := os.ReadFile(got)
	if err != nil {
		t.Fatal(err)
	}
	want := "-1 newyearsbot_linux_amd64.zip newyearsbot LICENSE README.md"
	if s := strings.Join(strings.Fields(string(args)), " "); s != want {
		t.Errorf("zip got %q, want %q", s, want)
	}
}
