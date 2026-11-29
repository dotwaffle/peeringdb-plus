package litefs_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dotwaffle/peeringdb-plus/internal/litefs"
)

func TestIsPrimaryAt(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name        string
		setup       func(t *testing.T) string
		wantPrimary bool
	}{
		{
			name: "file does not exist means we are primary",
			setup: func(t *testing.T) string {
				return filepath.Join(t.TempDir(), "nonexistent")
			},
			wantPrimary: true,
		},
		{
			name: "file exists means we are a replica",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				path := filepath.Join(dir, ".primary")
				if err := os.WriteFile(path, []byte("primary-host.internal"), 0o644); err != nil {
					t.Fatalf("writing test file: %v", err)
				}
				return path
			},
			wantPrimary: false,
		},
		{
			name: "empty file exists means we are a replica",
			setup: func(t *testing.T) string {
				dir := t.TempDir()
				path := filepath.Join(dir, ".primary")
				if err := os.WriteFile(path, []byte(""), 0o644); err != nil {
					t.Fatalf("writing test file: %v", err)
				}
				return path
			},
			wantPrimary: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			path := tt.setup(t)
			got := litefs.IsPrimaryAt(path)
			if got != tt.wantPrimary {
				t.Errorf("IsPrimaryAt(%q) = %v, want %v", path, got, tt.wantPrimary)
			}
		})
	}
}

func TestIsPrimaryWithFallback(t *testing.T) {
	// Not parallel: subtests that use t.Setenv cannot be parallel.

	tests := []struct {
		name        string
		setup       func(t *testing.T) (path string, envKey string)
		wantPrimary bool
	}{
		{
			name: "primary file exists means replica",
			setup: func(t *testing.T) (string, string) {
				dir := t.TempDir()
				path := filepath.Join(dir, ".primary")
				if err := os.WriteFile(path, []byte("primary-host.internal"), 0o644); err != nil {
					t.Fatalf("writing test file: %v", err)
				}
				return path, "TEST_IS_PRIMARY_1"
			},
			wantPrimary: false,
		},
		{
			name: "no file but litefs directory exists means primary",
			setup: func(t *testing.T) (string, string) {
				// Simulate LiteFS directory existing but no .primary file
				t.Setenv("FLY_PROCESS_GROUP", "primary")
				dir := t.TempDir() // acts as the litefs mount dir
				path := filepath.Join(dir, ".primary")
				// dir exists but .primary file does not
				return path, "TEST_IS_PRIMARY_2"
			},
			wantPrimary: true,
		},
		{
			name: "no file without a process group means replica",
			setup: func(t *testing.T) (string, string) {
				t.Setenv("FLY_PROCESS_GROUP", "")
				return filepath.Join(t.TempDir(), ".primary"), "TEST_IS_PRIMARY_7"
			},
			wantPrimary: false,
		},
		{
			// LiteFS shows no .primary file on a replica while no node
			// holds the lease (the primary restarts during a deploy). A
			// node outside the primary process group can never hold it.
			name: "no file outside the primary process group means replica",
			setup: func(t *testing.T) (string, string) {
				t.Setenv("FLY_PROCESS_GROUP", "replica")
				return filepath.Join(t.TempDir(), ".primary"), "TEST_IS_PRIMARY_8"
			},
			wantPrimary: false,
		},
		{
			// Without LiteFS there is no lease, so the process group
			// does not select the role.
			name: "no litefs directory ignores the process group",
			setup: func(t *testing.T) (string, string) {
				t.Setenv("FLY_PROCESS_GROUP", "replica")
				dir := filepath.Join(t.TempDir(), "nonexistent-litefs")
				envKey := "TEST_IS_PRIMARY_9"
				t.Setenv(envKey, "true")
				return filepath.Join(dir, ".primary"), envKey
			},
			wantPrimary: true,
		},
		{
			name: "ambiguous stat error fails safe to replica",
			setup: func(t *testing.T) (string, string) {
				// Put a regular file where a directory component is expected so
				// that os.Stat on the .primary path returns ENOTDIR rather than
				// ENOENT. errors.Is(err, os.ErrNotExist) is false for ENOTDIR,
				// so this exercises the ambiguous-error branch. The parent dir
				// of the path is that regular file (stats with a nil error but
				// IsDir()==false), so the buggy code fell through to the env
				// var and wrongly declared this node primary. The fix must
				// short-circuit to false (replica) before reaching that point.
				notADir := filepath.Join(t.TempDir(), "notadir")
				if err := os.WriteFile(notADir, []byte("x"), 0o644); err != nil {
					t.Fatalf("writing non-directory component: %v", err)
				}
				path := filepath.Join(notADir, ".primary")
				envKey := "TEST_IS_PRIMARY_ENOTDIR"
				// Env unset would default the buggy path to true; assert the
				// fail-safe wins regardless by leaving it unset.
				return path, envKey
			},
			wantPrimary: false,
		},
		{
			name: "no litefs directory falls back to env var true",
			setup: func(t *testing.T) (string, string) {
				// Use a non-existent directory to simulate no LiteFS
				dir := filepath.Join(t.TempDir(), "nonexistent-litefs")
				path := filepath.Join(dir, ".primary")
				envKey := "TEST_IS_PRIMARY_3"
				t.Setenv(envKey, "true")
				return path, envKey
			},
			wantPrimary: true,
		},
		{
			name: "no litefs directory falls back to env var false",
			setup: func(t *testing.T) (string, string) {
				dir := filepath.Join(t.TempDir(), "nonexistent-litefs")
				path := filepath.Join(dir, ".primary")
				envKey := "TEST_IS_PRIMARY_4"
				t.Setenv(envKey, "false")
				return path, envKey
			},
			wantPrimary: false,
		},
		{
			name: "no litefs directory and no env var defaults to true",
			setup: func(t *testing.T) (string, string) {
				dir := filepath.Join(t.TempDir(), "nonexistent-litefs")
				path := filepath.Join(dir, ".primary")
				envKey := "TEST_IS_PRIMARY_5"
				// Don't set the env var -- should default to true (assume primary for local dev)
				return path, envKey
			},
			wantPrimary: true,
		},
		{
			name: "no litefs directory and unparseable env var fails safe to replica",
			setup: func(t *testing.T) (string, string) {
				// An env value strconv.ParseBool can't decode ("maybe", a
				// typo'd config) must hit the parse-error fallback, which
				// fails toward primary for local dev -- NOT silently false.
				dir := filepath.Join(t.TempDir(), "nonexistent-litefs")
				path := filepath.Join(dir, ".primary")
				envKey := "TEST_IS_PRIMARY_6"
				t.Setenv(envKey, "maybe")
				return path, envKey
			},
			wantPrimary: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path, envKey := tt.setup(t)
			got := litefs.IsPrimaryWithFallback(path, envKey)
			if got != tt.wantPrimary {
				t.Errorf("IsPrimaryWithFallback(%q, %q) = %v, want %v", path, envKey, got, tt.wantPrimary)
			}
		})
	}
}

// TestPrimaryHost verifies that PrimaryHost returns the hostname in the
// lease file without the line end, and "" when there is no file.
func TestPrimaryHost(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, ".primary")
	if got := litefs.PrimaryHost(path); got != "" {
		t.Errorf("PrimaryHost without a lease file = %q, want \"\"", got)
	}
	if err := os.WriteFile(path, []byte("48e1ddea215398\n"), 0o600); err != nil {
		t.Fatalf("write lease file: %v", err)
	}
	if got := litefs.PrimaryHost(path); got != "48e1ddea215398" {
		t.Errorf("PrimaryHost = %q, want %q", got, "48e1ddea215398")
	}
}

// TestIsCandidate locks the mirror of the litefs.yml lease rule
// `candidate: ${FLY_PROCESS_GROUP == "primary"}`.
func TestIsCandidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		processGroup string
		want         bool
	}{
		{"primary", true},
		{"replica", false},
		{"", false},
		{"Primary", false},
	}
	for _, tt := range tests {
		if got := litefs.IsCandidate(tt.processGroup); got != tt.want {
			t.Errorf("IsCandidate(%q) = %v, want %v", tt.processGroup, got, tt.want)
		}
	}
}

// TestLiteFSConfigLease verifies that litefs.yml elects the process group
// that IsCandidate names, and that a candidate does not take the lease
// from the primary when it starts (promote: false). With promote: true,
// every restart of a standby candidate moves the lease to it, and each
// move cancels an in-flight sync cycle. It also verifies exit-on-error:
// true, so a startup error (such as a failed Consul lookup) restarts the
// machine instead of leaving LiteFS running without the application.
func TestLiteFSConfigLease(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("..", "..", "litefs.yml"))
	if err != nil {
		t.Fatalf("read litefs.yml: %v", err)
	}
	lines := map[string]bool{}
	for line := range strings.SplitSeq(string(b), "\n") {
		lines[strings.TrimSpace(line)] = true
	}
	for _, want := range []string{
		`candidate: ${FLY_PROCESS_GROUP == "` + litefs.CandidateProcessGroup + `"}`,
		"promote: false",
		"exit-on-error: true",
	} {
		if !lines[want] {
			t.Errorf("litefs.yml has no line %q", want)
		}
	}
}

// TestValidateEnvFallback locks the fail-fast contract for the
// PDBPLUS_IS_PRIMARY-style fallback variable: unset and boolean values
// pass, anything else errors so startup can abort with a clear message
// instead of coercing a typo into a cluster role.
func TestValidateEnvFallback(t *testing.T) {
	tests := []struct {
		name    string
		set     bool
		value   string
		wantErr bool
	}{
		{name: "unset is valid"},
		{name: "true", set: true, value: "true"},
		{name: "false", set: true, value: "false"},
		{name: "numeric one", set: true, value: "1"},
		{name: "typo yes", set: true, value: "yes", wantErr: true},
		{name: "garbage", set: true, value: "primary", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			const key = "PDBPLUS_TEST_IS_PRIMARY_VALIDATE"
			if tt.set {
				t.Setenv(key, tt.value)
			}
			err := litefs.ValidateEnvFallback(key)
			if tt.wantErr && err == nil {
				t.Errorf("ValidateEnvFallback(%q=%q) = nil, want error", key, tt.value)
			}
			if !tt.wantErr && err != nil {
				t.Errorf("ValidateEnvFallback(%q=%q) = %v, want nil", key, tt.value, err)
			}
		})
	}
}
