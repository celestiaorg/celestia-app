// Command fibre-readiness checks, on the host that will run Fibre, whether it
// can carry the validator's stake share of the target load.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"syscall"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/fibre/readiness"
	"github.com/cometbft/cometbft/crypto/ed25519"
)

const reportFile = "readiness-report.json"

func main() {
	ok, err := run()
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	if !ok {
		os.Exit(2)
	}
}

func run() (bool, error) {
	home := fibre.DefaultHome()
	if env := os.Getenv(fibre.EnvHome); env != "" {
		home = env
	}
	// Not the global set: the app packages register their own flags on it.
	flags := flag.NewFlagSet("fibre-readiness", flag.ContinueOnError)
	flags.StringVar(&home, "home", home, "fibre home directory; the store backend configured there is benchmarked")
	keyType := flags.String("consensus-key-type", ed25519.KeyType, "validator consensus keys (ed25519 or ml_dsa_65)")
	stakeFlag := flags.String("stake", "", "stake share of the validator as a percentage, such as 4.94% (required)")
	// Not ExitOnError: exit code 2 means NOT OK.
	flags.SetOutput(io.Discard)
	err := flags.Parse(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		flags.SetOutput(os.Stdout)
		flags.PrintDefaults()
		return true, nil
	}
	// A failed run, a bad flag included, must not leave the report of an earlier one.
	if rerr := os.Remove(reportFile); rerr != nil && !errors.Is(rerr, os.ErrNotExist) {
		return false, errors.Join(err, rerr)
	}
	if err != nil {
		return false, err
	}
	if flags.NArg() > 0 {
		return false, fmt.Errorf("unexpected argument %q", flags.Arg(0))
	}
	if runtime.GOOS != "linux" {
		return false, errors.New("fibre-readiness runs on Linux only: elsewhere its results are not valid")
	}

	number, isPercent := strings.CutSuffix(*stakeFlag, "%")
	percent, err := strconv.ParseFloat(number, 64)
	if !isPercent || err != nil || !(percent > 0 && percent <= 100) {
		return false, fmt.Errorf("--stake must be a percentage in (0, 100] with the %% sign, such as 4.94%%, got %q", *stakeFlag)
	}

	// A missing config would silently benchmark the default local store.
	cfgPath := fibre.DefaultConfigPath(home)
	if _, err := os.Stat(cfgPath); err != nil {
		return false, fmt.Errorf("no Fibre config at %s: pass the Fibre home of this validator with --home", cfgPath)
	}
	cfg := fibre.DefaultServerConfig()
	if err := cfg.Load(cfgPath); err != nil {
		return false, err
	}
	cfg.Path = home

	// Pebble logs to the standard logger.
	log.SetOutput(io.Discard)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	// So that a second signal kills the process.
	context.AfterFunc(ctx, stop)

	report, err := readiness.RunWithConsensusKey(ctx, cfg, percent/100, os.Stdout, *keyType)
	if err != nil {
		report.Error = err.Error()
	}
	if werr := report.Write(reportFile); werr != nil {
		return false, errors.Join(err, werr)
	}
	fmt.Printf("Written to ./%s\n", reportFile)
	return report.OK, err
}
