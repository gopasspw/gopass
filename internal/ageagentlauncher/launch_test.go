//go:build !windows

package ageagentlauncher

import (
	"context"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"

	"github.com/gopasspw/gopass/internal/backend/crypto/age"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const launchHelperMarker = "--gopass-agentlaunch-helper"

// TestLaunchStampsSpawnGuard proves launch() stamps age.SpawnGuardEnv on the
// spawned child, strips sensitive env vars such as GOPASS_AGE_PASSWORD and
// GOPASS_DEBUG_LOG_SECRETS, resolves os.Executable() instead of os.Args[0],
// and hands the started command to reapChild.
func TestLaunchStampsSpawnGuard(t *testing.T) {
	t.Setenv("GOPASS_AGE_PASSWORD", "super-secret-passphrase")
	t.Setenv("GOPASS_DEBUG_LOG_SECRETS", "1")
	t.Setenv("UNRELATED_SECRET", "must-not-leak")

	wantExe, err := resolveExecutable()
	require.NoError(t, err)

	origArgs0 := os.Args[0]
	os.Args[0] = "/spoofed/argv0/evil-binary"
	t.Cleanup(func() { os.Args[0] = origArgs0 })

	var spawned *exec.Cmd
	var capturedName string
	var capturedArgs []string
	var reaped *exec.Cmd

	origExec := execCommand
	origReap := reapChild
	execCommand = func(name string, args ...string) *exec.Cmd {
		capturedName = name
		capturedArgs = append([]string(nil), args...)
		spawned = exec.Command(wantExe, append([]string{"-test.run=^TestLaunchHelper$", "--", launchHelperMarker, name}, args...)...)

		return spawned
	}
	reapChild = func(cmd *exec.Cmd) {
		reaped = cmd
	}
	t.Cleanup(func() {
		execCommand = origExec
		reapChild = origReap
	})

	require.NoError(t, launch(context.Background()))
	require.NotNil(t, spawned, "launch did not build a command")
	assert.Equal(t, spawned, reaped, "launch must hand the started process to reapChild")
	assert.Equal(t, wantExe, capturedName, "launch must use os.Executable() rather than os.Args[0]")
	assert.Equal(t, []string{"age", "agent", "start"}, capturedArgs)

	for _, kv := range spawned.Env {
		assert.False(t, strings.HasPrefix(kv, "GOPASS_AGE_PASSWORD="), "GOPASS_AGE_PASSWORD must be stripped")
		assert.False(t, strings.HasPrefix(kv, "GOPASS_DEBUG_LOG_SECRETS="), "GOPASS_DEBUG_LOG_SECRETS must be stripped")
		assert.False(t, strings.HasPrefix(kv, "UNRELATED_SECRET="), "non-allowlisted vars must be stripped")
	}

	require.NoError(t, spawned.Wait(), "spawned helper process failed environment assertions")
}

// TestLaunchHelper is the child side of TestLaunchStampsSpawnGuard. It runs only
// when re-exec'd with launchHelperMarker in os.Args. Skips during normal test runs.
func TestLaunchHelper(t *testing.T) {
	if !slices.Contains(os.Args, launchHelperMarker) {
		t.Skip()
	}
	if os.Getenv(age.SpawnGuardEnv) != "1" {
		t.Fatalf("%s not set on spawned child", age.SpawnGuardEnv)
	}
	if _, ok := os.LookupEnv("GOPASS_AGE_PASSWORD"); ok {
		t.Fatal("GOPASS_AGE_PASSWORD leaked into spawned child")
	}
	if _, ok := os.LookupEnv("GOPASS_DEBUG_LOG_SECRETS"); ok {
		t.Fatal("GOPASS_DEBUG_LOG_SECRETS leaked into spawned child")
	}
	if _, ok := os.LookupEnv("UNRELATED_SECRET"); ok {
		t.Fatal("UNRELATED_SECRET leaked into spawned child")
	}
}

func TestFilteredAgentEnv(t *testing.T) {
	t.Parallel()

	in := []string{
		"HOME=/home/alice",
		"GOPASS_HOMEDIR=/tmp/gp",
		"GOPASS_AGE_PASSWORD=topsecret",
		"gopass_age_password=lowercase-secret",
		"GOPASS_DEBUG_LOG_SECRETS=1",
		"GOPASS_DEBUG=1",
		"AWS_SECRET_ACCESS_KEY=nope",
		age.SpawnGuardEnv + "=0",
	}

	got := filteredAgentEnv(in)
	assert.Contains(t, got, "HOME=/home/alice")
	assert.Contains(t, got, "GOPASS_HOMEDIR=/tmp/gp")
	assert.Contains(t, got, "GOPASS_DEBUG=1")
	assert.Contains(t, got, age.SpawnGuardEnv+"=1")
	assert.NotContains(t, got, age.SpawnGuardEnv+"=0")
	for _, kv := range got {
		assert.False(t, strings.HasPrefix(strings.ToUpper(kv), "GOPASS_AGE_PASSWORD="))
		assert.False(t, strings.HasPrefix(strings.ToUpper(kv), "GOPASS_DEBUG_LOG_SECRETS="))
		assert.False(t, strings.HasPrefix(strings.ToUpper(kv), "AWS_SECRET_ACCESS_KEY="))
	}
}
