package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joscaz/aircache/internal/bench"
	"github.com/joscaz/aircache/internal/discover"
	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/dxmt"
	"github.com/joscaz/aircache/internal/registry"
	"github.com/joscaz/aircache/internal/store"
)

func main() {
	if err := run(context.Background(), os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, args []string) error {
	if len(args) == 0 {
		printUsage()
		return nil
	}

	switch args[0] {
	case "detect":
		return cmdDetect(args[1:])
	case "inspect":
		return cmdInspect(ctx, args[1:])
	case "capture":
		return cmdCapture(ctx, args[1:])
	case "merge":
		return cmdMerge(ctx, args[1:])
	case "apply":
		return cmdApply(ctx, args[1:])
	case "pull":
		return cmdPull(ctx, args[1:])
	case "push":
		return cmdPush(ctx, args[1:])
	case "list":
		return cmdList(args[1:])
	case "bench":
		return cmdBench(ctx, args[1:])
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
}

func cmdDetect(args []string) error {
	fs := flag.NewFlagSet("detect", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output discovered bottles as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("usage: aircache detect [--json]")
	}

	scanner, err := discover.DefaultScanner()
	if err != nil {
		return err
	}

	bottles, err := scanner.Scan()
	if err != nil {
		return err
	}

	if *asJSON {
		if bottles == nil {
			bottles = []discover.Bottle{}
		}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(bottles)
	}

	if len(bottles) == 0 {
		fmt.Println("No Sikarugir, CrossOver, or Heroic bottles detected.")
		loose, looseErr := scanner.ScanLooseCaches()
		if looseErr == nil && len(loose) > 0 {
			fmt.Println("Loose DXMT caches:")
			for _, p := range loose {
				fmt.Printf("  %s\n", p)
			}
		}
		return nil
	}

	for i, b := range bottles {
		if i > 0 {
			fmt.Println()
		}
		fmt.Printf("%s (%s)\n", b.Name, b.Launcher)
		fmt.Printf("  Root:            %s\n", b.RootPath)
		fmt.Printf("  Prefix:          %s\n", b.PrefixPath)
		if b.DXMTVersion != "" {
			fmt.Printf("  DXMT:            %s\n", b.DXMTVersion)
		}
		fmt.Printf("  Suggested cache: %s\n", b.SuggestedCacheDir)
		if len(b.CacheFiles) == 0 {
			fmt.Printf("  Cache files:     (none)\n")
		} else {
			fmt.Printf("  Cache files:\n")
			for _, f := range b.CacheFiles {
				fmt.Printf("    %s\n", f)
			}
		}
	}
	return nil
}

func cmdInspect(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("inspect", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache inspect [--json] <path/to/shaders.db>")
	}

	report, err := dxmt.Inspect(ctx, fs.Arg(0))
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(report)
	}

	fmt.Printf("Path:        %s\n", report.Path)
	fmt.Printf("Table:       %s\n", report.TableName)
	fmt.Printf("Shaders:     %d (invalid: %d)\n", report.ShaderCount, report.InvalidCount)
	fmt.Printf("AIR Targets: %s\n", strings.Join(report.AIRTargets, ", "))
	fmt.Printf("Size:        %d bytes (blobs: %d bytes)\n", report.SizeBytes, report.TotalBlobSize)
	fmt.Printf("SHA-256:     %s\n", report.SHA256)
	return nil
}

func cmdCapture(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("capture", flag.ContinueOnError)
	gameID := fs.String("game", "", "game identifier (e.g. unigine-heaven)")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *gameID == "" || fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache capture --game <id> <path/to/shaders.db>")
	}
	if err := domain.ValidateGameID(*gameID); err != nil {
		return err
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp("", "aircache-capture-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	srcPath := fs.Arg(0)
	cleanPath := filepath.Join(tmpDir, filepath.Base(srcPath))
	exported, err := dxmt.ExportClean(ctx, srcPath, cleanPath)
	if err != nil {
		return err
	}

	entry, err := st.Put(cleanPath, domain.Manifest{
		Version:     domain.ManifestVersion,
		GameID:      *gameID,
		Backend:     domain.BackendDXMT,
		DBName:      exported.DBName,
		TableName:   exported.TableName,
		AIRTarget:   exported.AIRTarget,
		ShaderCount: exported.ShaderCount,
		SizeBytes:   exported.SizeBytes,
		SHA256:      exported.SHA256,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Captured %s (%d shaders, %s)\n", entry.Manifest.GameID, entry.Manifest.ShaderCount, entry.Manifest.AIRTarget)
	fmt.Printf("SHA-256: %s\n", entry.Manifest.SHA256)
	fmt.Printf("Store:   %s\n", entry.Dir)
	return nil
}

func cmdMerge(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("merge", flag.ContinueOnError)
	gameID := fs.String("game", "", "game identifier for the merged cache")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *gameID == "" || fs.NArg() < 2 {
		return fmt.Errorf("usage: aircache merge --game <id> <db1> <db2> [db3...]")
	}
	if err := domain.ValidateGameID(*gameID); err != nil {
		return err
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}

	tmpDir, err := os.MkdirTemp("", "aircache-merge-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmpDir)

	srcPaths := fs.Args()
	cleanPath := filepath.Join(tmpDir, filepath.Base(srcPaths[0]))
	merged, err := dxmt.Merge(ctx, srcPaths, cleanPath)
	if err != nil {
		return err
	}

	entry, err := st.Put(cleanPath, domain.Manifest{
		Version:     domain.ManifestVersion,
		GameID:      *gameID,
		Backend:     domain.BackendDXMT,
		DBName:      merged.DBName,
		TableName:   merged.TableName,
		AIRTarget:   merged.AIRTarget,
		ShaderCount: merged.ShaderCount,
		SizeBytes:   merged.SizeBytes,
		SHA256:      merged.SHA256,
	})
	if err != nil {
		return err
	}

	fmt.Printf("Merged %d caches for %s -> %d unique shaders (%d duplicates skipped)\n",
		merged.SourcesProcessed, entry.Manifest.GameID, entry.Manifest.ShaderCount, merged.DuplicatesSkip)
	fmt.Printf("SHA-256: %s\n", entry.Manifest.SHA256)
	fmt.Printf("Store:   %s\n", entry.Dir)
	return nil
}

func cmdApply(_ context.Context, args []string) error {
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	targetDir := fs.String("target", "", "target DXMT_SHADER_CACHE_PATH directory (mutually exclusive with --bottle)")
	bottleName := fs.String("bottle", "", "detected bottle name to resolve target cache directory (mutually exclusive with --target)")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *targetDir != "" && *bottleName != "" {
		return fmt.Errorf("--target and --bottle are mutually exclusive")
	}
	if (*targetDir == "" && *bottleName == "") || fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache apply (--target <dir> | --bottle <name>) <game-or-hash>")
	}

	resolvedTarget := *targetDir
	if *bottleName != "" {
		scanner, err := discover.DefaultScanner()
		if err != nil {
			return err
		}
		bottle, err := scanner.FindByName(*bottleName)
		if err != nil {
			return err
		}
		resolvedTarget = bottle.SuggestedCacheDir
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}

	entry, installedPath, err := st.Apply(fs.Arg(0), resolvedTarget)
	if err != nil {
		return err
	}

	fmt.Printf("Applied %s (%d shaders, %s)\n", entry.Manifest.GameID, entry.Manifest.ShaderCount, domain.ShortHash(entry.Manifest.SHA256))
	fmt.Printf("Target: %s\n", installedPath)
	return nil
}

func cmdPull(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("pull", flag.ContinueOnError)
	regURL := fs.String("registry", os.Getenv("AIRCACHE_REGISTRY"), "registry HTTP(S) URL or local directory (or $AIRCACHE_REGISTRY)")
	token := fs.String("token", os.Getenv("AIRCACHE_TOKEN"), "optional bearer token (or $AIRCACHE_TOKEN)")
	targetDir := fs.String("target", "", "optional target DXMT_SHADER_CACHE_PATH to apply immediately (mutually exclusive with --bottle)")
	bottleName := fs.String("bottle", "", "optional detected bottle name to apply immediately (mutually exclusive with --target)")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *targetDir != "" && *bottleName != "" {
		return fmt.Errorf("--target and --bottle are mutually exclusive")
	}
	if *regURL == "" || fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache pull --registry <url-or-dir> [--target <dir> | --bottle <name>] <game-or-hash>")
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}
	client, err := registry.NewClient(*regURL, *token)
	if err != nil {
		return err
	}

	res, err := client.Pull(ctx, fs.Arg(0), st)
	if err != nil {
		return err
	}
	fmt.Printf("Pulled %s (%d shaders, %s)\n", res.Entry.Manifest.GameID, res.Entry.Manifest.ShaderCount, res.Entry.Manifest.AIRTarget)
	fmt.Printf("SHA-256: %s\n", res.Entry.Manifest.SHA256)
	fmt.Printf("Store:   %s\n", res.Entry.Dir)

	resolvedTarget := *targetDir
	if *bottleName != "" {
		scanner, err := discover.DefaultScanner()
		if err != nil {
			return err
		}
		bottle, err := scanner.FindByName(*bottleName)
		if err != nil {
			return err
		}
		resolvedTarget = bottle.SuggestedCacheDir
	}
	if resolvedTarget != "" {
		_, installedPath, err := st.Apply(res.Entry.Manifest.GameID, resolvedTarget)
		if err != nil {
			return err
		}
		fmt.Printf("Applied: %s\n", installedPath)
	}
	return nil
}

func cmdPush(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("push", flag.ContinueOnError)
	regURL := fs.String("registry", os.Getenv("AIRCACHE_REGISTRY"), "registry HTTP(S) URL or local directory (or $AIRCACHE_REGISTRY)")
	token := fs.String("token", os.Getenv("AIRCACHE_TOKEN"), "optional bearer token (or $AIRCACHE_TOKEN)")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *regURL == "" || fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache push --registry <url-or-dir> <game-or-hash>")
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}
	entry, err := st.Resolve(fs.Arg(0))
	if err != nil {
		return err
	}
	client, err := registry.NewClient(*regURL, *token)
	if err != nil {
		return err
	}

	pushed, err := client.Push(ctx, entry)
	if err != nil {
		return err
	}
	fmt.Printf("Pushed %s (%d shaders, %s)\n", pushed.GameID, pushed.ShaderCount, domain.ShortHash(pushed.SHA256))
	fmt.Printf("Remote:  %s/%s\n", client.BaseURL, pushed.BlobPath)
	return nil
}

func cmdList(args []string) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}

	entries, err := st.List()
	if err != nil {
		return err
	}
	if len(entries) == 0 {
		fmt.Println("No shader caches stored yet.")
		return nil
	}

	for _, e := range entries {
		fmt.Printf("%-24s  %5d shaders  %-24s  %s\n",
			e.Manifest.GameID, e.Manifest.ShaderCount, e.Manifest.AIRTarget, domain.ShortHash(e.Manifest.SHA256))
	}
	return nil
}

func cmdBench(ctx context.Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: aircache bench <snapshot|compare> [flags]")
	}

	switch args[0] {
	case "snapshot":
		return cmdBenchSnapshot(ctx, args[1:])
	case "compare":
		return cmdBenchCompare(args[1:])
	default:
		return fmt.Errorf("unknown bench subcommand %q (expected snapshot or compare)", args[0])
	}
}

func cmdBenchSnapshot(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("bench snapshot", flag.ContinueOnError)
	label := fs.String("label", "", "snapshot label (e.g. cold-before, cold-after, imported-after, warm-after)")
	cacheDir := fs.String("cache-dir", "", "DXMT_SHADER_CACHE_PATH directory to inspect")
	logPath := fs.String("log", "", "optional Wine/DXMT log file to scan for CacheWriter lock errors")
	frameTimesPath := fs.String("frametimes", "", "optional CSV or Metal HUD frame-time log file")
	outPath := fs.String("out", "", "optional output JSON file path (prints JSON to stdout if omitted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *label == "" || *cacheDir == "" || fs.NArg() != 0 {
		return fmt.Errorf("usage: aircache bench snapshot --label <name> --cache-dir <dir> [--log <wine.log>] [--frametimes <file>] [--out <file.json>]")
	}

	snap, err := bench.CaptureSnapshot(ctx, bench.SnapshotOptions{
		Label:          *label,
		CacheDir:       *cacheDir,
		LogPath:        *logPath,
		FrameTimesPath: *frameTimesPath,
	})
	if err != nil {
		return err
	}

	if *outPath != "" {
		if err := bench.SaveSnapshot(*outPath, snap); err != nil {
			return err
		}
		fmt.Printf("Saved snapshot %q (%d shaders, WAL %d bytes, lock errors %d) -> %s\n",
			snap.Label, snap.ShaderCount, snap.WALSizeBytes, snap.CacheWriterLockErrors, *outPath)
		return nil
	}

	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(snap)
}

func cmdBenchCompare(args []string) error {
	fs := flag.NewFlagSet("bench compare", flag.ContinueOnError)
	asJSON := fs.Bool("json", false, "output diff report as JSON")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		return fmt.Errorf("usage: aircache bench compare [--json] <baseline.json> <candidate.json>")
	}

	baseline, err := bench.LoadSnapshot(fs.Arg(0))
	if err != nil {
		return err
	}
	candidate, err := bench.LoadSnapshot(fs.Arg(1))
	if err != nil {
		return err
	}

	report := bench.Compare(baseline, candidate)
	if *asJSON {
		data, err := bench.FormatJSON(report)
		if err != nil {
			return err
		}
		_, err = os.Stdout.Write(data)
		return err
	}

	fmt.Print(bench.FormatMarkdown(report))
	return nil
}

func openStore(override string) (*store.Store, error) {
	if override != "" {
		return store.New(override), nil
	}
	root, err := store.DefaultRoot()
	if err != nil {
		return nil, err
	}
	return store.New(root), nil
}

func printUsage() {
	fmt.Print(`aircache - Portable, content-addressed Metal AIR shader cache manager for macOS (DXMT)

Usage:
  aircache detect  [--json]
  aircache inspect [--json] <path/to/shaders.db>
  aircache capture --game <id> <path/to/shaders.db>
  aircache merge   --game <id> <db1> <db2> [db3...]
  aircache apply   (--target <dir> | --bottle <name>) <game-or-hash>
  aircache pull    --registry <url-or-dir> [--target <dir> | --bottle <name>] <game-or-hash>
  aircache push    --registry <url-or-dir> <game-or-hash>
  aircache list
  aircache bench snapshot --label <name> --cache-dir <dir> [--log <wine.log>] [--frametimes <file>] [--out <file.json>]
  aircache bench compare [--json] <baseline.json> <candidate.json>
`)
}
