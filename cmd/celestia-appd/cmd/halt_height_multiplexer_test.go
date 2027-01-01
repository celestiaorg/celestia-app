//go:build multiplexer

package cmd

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/celestiaorg/celestia-app/v13/app"
	"github.com/celestiaorg/celestia-app/v13/test/util/testnode"
	"github.com/cometbft/cometbft/rpc/client/http"
	svrcmd "github.com/cosmos/cosmos-sdk/server/cmd"
	"github.com/stretchr/testify/require"
)

// runAppdEnv makes the test binary behave like celestia-appd, so that tests can
// run a node in its own process without building celestia-appd first.
const runAppdEnv = "TEST_RUN_AS_APPD"

func TestMain(m *testing.M) {
	if os.Getenv(runAppdEnv) != "" {
		if err := svrcmd.Execute(NewRootCmd(), app.EnvPrefix, app.NodeHome); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

// TestHaltHeight verifies that a multiplexer node on app version 3 shuts down
// at halt-height, and starts again once halt-height is removed. See
// https://github.com/celestiaorg/celestia-app/issues/5200.
func TestHaltHeight(t *testing.T) {
	const haltHeight = 5

	node := newV3Node(t)

	node.setHaltHeight(haltHeight)
	node.start()
	require.Error(t, node.waitForExit(), "the node exits with an error when it halts")
	require.Contains(t, node.logs.String(), fmt.Sprintf("halting node per configuration at height %d", haltHeight))
	// An embedded app that outlives the node keeps its database lock and the
	// ABCI address, which breaks the next start.
	node.requireEmbeddedAppStopped()

	node.setHaltHeight(0)
	node.start()
	node.waitForHeight(haltHeight + 2)
	require.NoError(t, node.cmd.Process.Signal(syscall.SIGINT))
	require.NoError(t, node.waitForExit())
	node.requireEmbeddedAppStopped()
}

// appdNode is a single validator node that runs in its own process.
type appdNode struct {
	t        *testing.T
	userHome string
	home     string
	rpcAddr  string
	abciAddr string
	p2pAddr  string
	grpcAddr string

	cmd    *exec.Cmd
	exited chan error
	logs   *bytes.Buffer // only read after the process exited
}

// newV3Node creates the home directory of a single validator chain whose
// genesis is at app version 3.
func newV3Node(t *testing.T) *appdNode {
	t.Helper()
	userHome := t.TempDir()
	n := &appdNode{
		t:        t,
		userHome: userHome,
		home:     filepath.Join(userHome, ".celestia-app"),
		rpcAddr:  freeAddr(),
		abciAddr: freeAddr(),
		p2pAddr:  freeAddr(),
		grpcAddr: freeAddr(),
	}
	// The embedded app runs in its own process group from the node's home
	// directory, so match it by path.
	t.Cleanup(func() { _ = exec.Command("pkill", "-KILL", "-f", n.embeddedAppDir()).Run() })

	const chainID = "test"
	n.run("passthrough", "v3", "init", "validator", "--chain-id", chainID)
	n.run("keys", "add", "validator", "--keyring-backend", "test")
	n.run("passthrough", "v3", "add-genesis-account", "validator", "1000000000000utia", "--keyring-backend", "test")
	n.run("passthrough", "v3", "gentx", "validator", "5000000000utia", "--fees", "500utia", "--chain-id", chainID, "--keyring-backend", "test")
	n.run("passthrough", "v3", "collect-gentxs")
	return n
}

func (n *appdNode) embeddedAppDir() string {
	return filepath.Join(n.home, "bin")
}

func (n *appdNode) command(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], append(args, "--home", n.home)...)
	cmd.Env = append(os.Environ(), runAppdEnv+"=1", "HOME="+n.userHome)
	// Do not wait forever for an orphaned embedded app to close the output.
	cmd.WaitDelay = time.Second
	return cmd
}

// run runs a celestia-appd command to completion.
func (n *appdNode) run(args ...string) {
	n.t.Helper()
	output, err := n.command(args...).CombinedOutput()
	require.NoError(n.t, err, "%s: %s", strings.Join(args, " "), output)
}

func (n *appdNode) setHaltHeight(height uint64) {
	n.t.Helper()
	path := filepath.Join(n.home, "config", "app.toml")
	config, err := os.ReadFile(path)
	require.NoError(n.t, err)
	pattern := regexp.MustCompile(`(?m)^halt-height = .*$`)
	require.Regexp(n.t, pattern, string(config))
	config = pattern.ReplaceAll(config, fmt.Appendf(nil, "halt-height = %d", height))
	require.NoError(n.t, os.WriteFile(path, config, 0o644))
}

func (n *appdNode) start() {
	n.t.Helper()
	n.cmd = n.command(
		"start",
		"--force-no-bbr",
		"--timeout-commit=100ms",
		"--api.enable=false",
		"--grpc.enable=false",
		"--rpc.laddr=tcp://"+n.rpcAddr,
		"--rpc.grpc_laddr=tcp://"+n.grpcAddr,
		"--p2p.laddr=tcp://"+n.p2pAddr,
		"--proxy_app=tcp://"+n.abciAddr,
		"--address=tcp://"+n.abciAddr,
	)
	logs := &bytes.Buffer{}
	n.logs = logs
	n.cmd.Stdout, n.cmd.Stderr = logs, logs
	require.NoError(n.t, n.cmd.Start())

	cmd, exited := n.cmd, make(chan error, 1)
	n.exited = exited
	go func() {
		exited <- cmd.Wait()
		close(exited)
	}()
	n.t.Cleanup(func() {
		_ = cmd.Process.Kill()
		for range exited { // wait for the exit, if the test did not
		}
		if n.t.Failed() {
			n.t.Logf("node logs:\n%s", logs)
		}
	})
}

// waitForExit waits for the node process to exit and returns its exit error.
func (n *appdNode) waitForExit() error {
	n.t.Helper()
	select {
	case err := <-n.exited:
		return err
	case <-time.After(time.Minute):
		require.FailNow(n.t, "the node did not exit")
		return nil
	}
}

func (n *appdNode) waitForHeight(height int64) {
	n.t.Helper()
	client, err := http.New("tcp://"+n.rpcAddr, "/websocket")
	require.NoError(n.t, err)

	deadline := time.After(time.Minute)
	for {
		status, err := client.Status(context.Background())
		if err == nil && status.SyncInfo.LatestBlockHeight >= height {
			return
		}
		select {
		case err := <-n.exited:
			require.FailNow(n.t, "the node exited early", "want height %d: %v", height, err)
		case <-deadline:
			require.FailNow(n.t, "the node did not reach the height", "want height %d: %v", height, err)
		case <-time.After(100 * time.Millisecond):
		}
	}
}

func (n *appdNode) requireEmbeddedAppStopped() {
	n.t.Helper()
	// pgrep exits with 1 when no process matches.
	output, err := exec.Command("pgrep", "-f", n.embeddedAppDir()).Output()
	var exitErr *exec.ExitError
	require.ErrorAs(n.t, err, &exitErr, "the embedded app is still running with PID %s", output)
	require.Equal(n.t, 1, exitErr.ExitCode())
}

// freeAddr returns a loopback address with a port that is currently free.
func freeAddr() string {
	return fmt.Sprintf("127.0.0.1:%d", testnode.GetDeterministicPort())
}
