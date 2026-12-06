package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/joscaz/aircache/internal/domain"
	"github.com/joscaz/aircache/internal/dxmt"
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
	case "inspect":
		return cmdInspect(ctx, args[1:])
	case "capture":
		return cmdCapture(ctx, args[1:])
	case "merge":
		return cmdMerge(ctx, args[1:])
	case "apply":
		return cmdApply(ctx, args[1:])
	case "list":
		return cmdList(args[1:])
	case "-h", "--help", "help":
		printUsage()
		return nil
	default:
		printUsage()
		return fmt.Errorf("unknown command %q", args[0])
	}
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
	targetDir := fs.String("target", "", "target DXMT_SHADER_CACHE_PATH directory")
	storeRoot := fs.String("store", "", "override local store root (default ~/.local/share/aircache)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *targetDir == "" || fs.NArg() != 1 {
		return fmt.Errorf("usage: aircache apply --target <dir> <game-or-hash>")
	}

	st, err := openStore(*storeRoot)
	if err != nil {
		return err
	}

	entry, installedPath, err := st.Apply(fs.Arg(0), *targetDir)
	if err != nil {
		return err
	}

	fmt.Printf("Applied %s (%d shaders, %s)\n", entry.Manifest.GameID, entry.Manifest.ShaderCount, entry.Manifest.SHA256[:12])
	fmt.Printf("Target: %s\n", installedPath)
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
			e.Manifest.GameID, e.Manifest.ShaderCount, e.Manifest.AIRTarget, e.Manifest.SHA256[:12])
	}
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
  aircache inspect [--json] <path/to/shaders.db>
  aircache capture --game <id> <path/to/shaders.db>
  aircache merge   --game <id> <db1> <db2> [db3...]
  aircache apply   --target <dir> <game-or-hash>
  aircache list
`)
}
