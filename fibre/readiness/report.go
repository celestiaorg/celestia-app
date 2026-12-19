package readiness

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"strings"

	"github.com/celestiaorg/celestia-app/v13/fibre"
	"github.com/celestiaorg/celestia-app/v13/pkg/appconsts"
	fibretypes "github.com/celestiaorg/celestia-app/v13/x/fibre/types"
	"github.com/cockroachdb/pebble/v2/vfs"
	"github.com/cometbft/cometbft/crypto/ed25519"
	"github.com/dustin/go-humanize"
	"golang.org/x/sync/errgroup"
)

type diskResult struct {
	Free        int64 `json:"free_bytes"`
	Target      int64 `json:"target_bytes"`
	FreeFiles   int64 `json:"free_inodes,omitempty"` // only where the number of inodes is fixed
	TargetFiles int64 `json:"target_inodes,omitempty"`
	OK          bool  `json:"ok"`
}

// Report is the content of readiness-report.json. A check that is absent or
// has no_verdict set was not measured to the end.
type Report struct {
	ConsensusKeyType string         `json:"consensus_key_type"`
	PFFsPerBlock     int            `json:"pffs_per_block"`
	ThresholdVersion string         `json:"threshold_version"`
	ToolCommit       string         `json:"tool_commit"`
	Stake            float64        `json:"stake"`
	Rows             int            `json:"rows"`
	StorageBackend   string         `json:"storage_backend"`
	Store            *storeResult   `json:"store,omitempty"`
	Disk             *diskResult    `json:"disk_capacity,omitempty"`
	Consensus        *blockCheck    `json:"consensus,omitempty"`
	Network          *networkResult `json:"network,omitempty"`
	Error            string         `json:"error,omitempty"`
	OK               bool           `json:"ok"`
}

// Run checks the store backend configured in cfg against a validator's share
// of the load, with full PayForFibre blocks executing alongside and, given a
// reference node, the network path to it. On an error the report keeps what
// was measured.
func Run(ctx context.Context, cfg fibre.ServerConfig, stake float64, reference string, out io.Writer) (Report, error) {
	return RunWithConsensusKey(ctx, cfg, stake, reference, out, ed25519.KeyType)
}

// RunWithConsensusKey runs both the store and consensus workloads with the
// requested validator key type. The payment account still uses secp256k1.
func RunWithConsensusKey(ctx context.Context, cfg fibre.ServerConfig, stake float64, reference string, out io.Writer, keyType string) (Report, error) {
	w, err := newWorkload(stake, keyType)
	r := Report{
		ConsensusKeyType: keyType,
		PFFsPerBlock:     w.pffsPerBlock,
		ThresholdVersion: thresholdVersion,
		ToolCommit:       toolCommit(),
		Stake:            stake,
		Rows:             w.rows,
		StorageBackend:   cfg.StorageBackend,
	}
	if err != nil {
		return r, err
	}
	if err := cfg.StoreConfig.Validate(); err != nil {
		return r, err
	}
	object := cfg.StorageBackend == objectBackend
	if object {
		cfg.ObjectStorage.Prefix = path.Join(strings.Trim(cfg.ObjectStorage.Prefix, "/"), "readiness-bench")
	} else {
		if err := probeRename(cfg.Path); err != nil {
			return r, err
		}
		// After the probe, staging is on the filesystem of the shards too.
		cfg.Path = filepath.Join(cfg.Path, shardsDir)
	}

	fmt.Fprintf(out, "Stake %.6g%%  ->  %d/%d rows\n", stake*100, w.rows, fibre.DefaultProtocolParams.Rows)
	fmt.Fprintf(out, "Consensus workload: %s, %d of %d PFFs per block (%d signatures each)\n", keyType, w.pffsPerBlock, appconsts.MaxPayForFibreMessages, benchQuorum)
	if w.pffsPerBlock < appconsts.MaxPayForFibreMessages {
		fmt.Fprintln(out, "The block or square byte budget limits the PFF count. The target storage byte rate stays the same.")
	}
	fmt.Fprintf(out, "WARNING: this puts full Fibre load on this host for about %.0f min.\n", w.duration.Minutes())
	if object {
		fmt.Fprintf(out, "WARNING: this writes about %s to bucket %s under %s and deletes it; you pay for those requests.\n"+
			"    Run it with the fibre service's credentials. On a versioned bucket the deleted objects remain as noncurrent versions until they expire.\n",
			humanize.IBytes(uint64(w.benchBytes())), cfg.ObjectStorage.Bucket, cfg.ObjectStorage.Prefix)
	}
	fmt.Fprintf(out, "Thresholds %s (PROVISIONAL, formulas only)\n\n", thresholdVersion)

	// On its own, before the store run, so that neither disturbs the other.
	if reference != "" {
		if r.Network, err = checkNetwork(ctx, reference, w.ingress(), defaultNet, out); err != nil {
			return r, fmt.Errorf("network check: %w", err)
		}
	}

	// A bucket has no capacity to check.
	if !object {
		usage, err := vfs.Default.GetDiskUsage(cfg.Path)
		if err != nil {
			return r, fmt.Errorf("reading free space of %s: %w", cfg.Path, err)
		}
		retention := fibretypes.DefaultShardRetention.Seconds()
		d := &diskResult{Free: int64(usage.AvailBytes), Target: int64(w.written() * retention)}
		// A shard is a file, and a filesystem with fixed inodes can run out of them first.
		if d.FreeFiles, err = freeInodes(cfg.Path); err != nil {
			return r, fmt.Errorf("reading free inodes of %s: %w", cfg.Path, err)
		} else if d.FreeFiles > 0 {
			for _, l := range w.loads {
				d.TargetFiles += int64(l.perSecond * retention)
			}
		}
		d.OK = d.Free >= d.Target && d.FreeFiles >= d.TargetFiles
		r.Disk = d
	}
	if r.Disk != nil && r.Disk.Free < w.benchBytes() {
		const reason = "not enough free disk space for the run"
		r.Store = &storeResult{NoVerdict: reason}
		r.Consensus = &blockCheck{Target: blockLimit.Seconds(), NoVerdict: reason}
	} else {
		r.Store, r.Consensus, err = runStore(ctx, cfg, w, out)
	}
	r.print(out)
	if err != nil {
		return r, err
	}
	r.OK = r.Store.OK && (r.Disk == nil || r.Disk.OK) && r.Consensus.OK && (r.Network == nil || r.Network.ok())
	fmt.Fprintln(out, "RESULT: "+verdict(r.OK))
	return r, nil
}

const shardsDir = "shards"

// probeRename moves a new file from staging/ to shards/ in the Fibre home, as
// every upload does: a rename fails across filesystems.
func probeRename(home string) error {
	staging, shards := filepath.Join(home, "staging"), filepath.Join(home, shardsDir)
	// The Fibre server creates them as well.
	for _, dir := range []string{staging, shards} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	f, err := os.CreateTemp(staging, "readiness-probe-")
	if err != nil {
		return err
	}
	_ = f.Close()
	moved := filepath.Join(shards, filepath.Base(f.Name()))
	if err := os.Rename(f.Name(), moved); err != nil {
		_ = os.Remove(f.Name())
		return fmt.Errorf("configuration: every Fibre upload would fail on this host. It renames a shard from %s into %s, "+
			"and that fails, typically because they are on different filesystems: put both on the same one: %w", staging, shards, err)
	}
	return os.Remove(moved)
}

// errStopped cancels the consensus blocks when the store run stops early.
var errStopped = errors.New("the store run was stopped early")

func runStore(ctx context.Context, cfg fibre.ServerConfig, w workload, out io.Writer) (res *storeResult, check *blockCheck, err error) {
	bench, err := newStoreBench(ctx, cfg, w, out)
	if err != nil {
		return nil, nil, err
	}
	defer func() {
		shutdown, leftover := bench.close()
		if shutdown != nil {
			fmt.Fprintf(out, "WARNING: %v\n", shutdown)
		}
		// A validator that cannot delete its bench data cannot prune either.
		err = errors.Join(err, leftover)
	}()

	blocks := int(w.duration / blockInterval())
	fmt.Fprintf(out, "Preparing %d blocks of signed PayForFibre transactions...\n\n", blocks)
	consensus, err := newConsensusBench(ctx, blocks, w)
	if err != nil {
		return nil, nil, fmt.Errorf("preparing consensus blocks: %w", err)
	}
	check = &blockCheck{Target: blockLimit.Seconds()}
	g, gctx := errgroup.WithContext(ctx)
	g.Go(func() error { return consensus.run(gctx, check) })
	g.Go(func() error {
		r, err := bench.run(gctx)
		res = &r
		if err == nil && r.Aborted {
			return errStopped
		}
		return err
	})
	if err = g.Wait(); errors.Is(err, errStopped) {
		err, check.NoVerdict = nil, errStopped.Error()
	}
	// A stalled block also costs the slots it ran over.
	check.OK = check.NoVerdict == "" && check.P95 <= check.Target && check.Blocks*100 >= check.Expected*95
	return res, check, cmp.Or(ctx.Err(), err)
}

// print shows each check against its target, and under it what explains the
// result. The counts are in the report.
func (r Report) print(out io.Writer) {
	if n := r.Network; n != nil {
		for _, d := range []struct {
			name string
			r    *rateResult
		}{{"Network download from reference node", &n.Download}, {"Network upload to reference node", n.Upload}} {
			if d.r == nil {
				continue
			}
			detail := ""
			if d.r.FailedConns > 0 {
				detail = fmt.Sprintf("%d of %d connections failed, such as: %s", d.r.FailedConns, d.r.Conns, d.r.FirstError)
			}
			show(out, d.name, "", rate(d.r.Result), rate(d.r.Target), d.r.OK, detail)
		}
	}
	if s := r.Store; s != nil {
		detail := fmt.Sprintf("reads %s of %s; for a 50/50 mix by bytes of large and small blobs", rate(s.ReadResult), rate(s.ReadTarget))
		if s.Aborted {
			detail += "; stopped early: it could no longer pass"
		}
		if !s.OK && s.FirstError != "" {
			detail += "; first error: " + s.FirstError
		}
		show(out, "Store ("+r.StorageBackend+")", s.NoVerdict, rate(s.Result), rate(s.Target), s.OK, detail)
	}
	if d := r.Disk; d != nil {
		detail := ""
		if d.FreeFiles < d.TargetFiles {
			detail = fmt.Sprintf("only %d free inodes: %d shard files need one each", d.FreeFiles, d.TargetFiles)
		}
		show(out, "Disk capacity", "", humanize.IBytes(uint64(d.Free)), humanize.IBytes(uint64(d.Target)), d.OK, detail)
	}
	if c := r.Consensus; c != nil {
		detail := ""
		if !c.OK {
			detail = fmt.Sprintf("%d of %d blocks completed in the window", c.Blocks, c.Expected)
		}
		show(out, "PFF app processing under local Fibre load", c.NoVerdict, fmt.Sprintf("%.2f s", c.P95), fmt.Sprintf("%.2f s", c.Target), c.OK, detail)
	}
}

func show(out io.Writer, name, noVerdict, result, target string, ok bool, detail string) {
	if noVerdict != "" {
		fmt.Fprintf(out, "%-*s  not measured: %s\n", nameWidth, name, noVerdict)
		return
	}
	fmt.Fprintf(out, "%-*s  result %-11s  target %-11s  %s\n", nameWidth, name, result, target, verdict(ok))
	if detail != "" {
		fmt.Fprintf(out, "    %s\n", detail)
	}
}

func (r Report) Write(path string) error {
	data, err := json.MarshalIndent(r, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

const nameWidth = 41

func verdict(ok bool) string {
	if ok {
		return "OK"
	}
	return "NOT OK"
}

func rate(bytesPerSecond float64) string { return humanize.IBytes(uint64(bytesPerSecond)) + "/s" }

func toolCommit() string {
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, s := range info.Settings {
			if s.Key == "vcs.revision" {
				return s.Value
			}
		}
	}
	return "unknown"
}
