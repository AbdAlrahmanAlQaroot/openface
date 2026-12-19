package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/openface-ai/openface/pkg/manifest"
)

func cmdTrust(args []string) error {
	return cmdTrustWithWriter(args, os.Stdout)
}

func cmdTrustWithWriter(args []string, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	if len(args) == 0 {
		return cmdTrustList(nil, out)
	}
	switch args[0] {
	case "-h", "--help", "help":
		printTrustUsage(out)
		return nil
	case "list", "ls":
		return cmdTrustList(args[1:], out)
	case "add":
		return cmdTrustAdd(args[1:], out)
	case "rm", "remove":
		return cmdTrustRemove(args[1:], out)
	default:
		// Allow `openface trust --json` or `openface trust --store ...` directly.
		if strings.HasPrefix(args[0], "-") {
			return cmdTrustList(args, out)
		}
		return fmt.Errorf("unknown trust subcommand %q (expected: list, add, rm)", args[0])
	}
}

func printTrustUsage(out io.Writer) {
	fmt.Fprint(out, `openface trust — Manage trusted Ed25519 witness public keys (~/.openface/witnesses.json)

Usage:
  openface trust [list] [--json] [--store <path>]             List built-in and user-added witness keys
  openface trust add <pubkey_hex> [--label <name>] [--store]  Add a canonical Ed25519 witness public key
  openface trust rm <pubkey_or_label> [--store <path>]        Remove a user-added witness key (alias: remove)

Notes:
  - Built-in OpenFace witness keys are pinned and cannot be removed.
  - Added witness keys are validated as canonical non-small-order Ed25519 points and stored atomically (mode 0600).
  - Effective trust set merges built-in keys + user trust store (override with --trusted-witnesses / OPENFACE_TRUSTED_WITNESSES).
`)
}

func resolveEffectiveTrustStorePath(flagPath string) string {
	if p := strings.TrimSpace(flagPath); p != "" {
		return p
	}
	return manifest.DefaultTrustStorePath()
}

func cmdTrustList(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("trust list", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "Output trusted witness list as JSON")
	storePath := fs.String("store", "", "Optional witness trust store JSON path (default ~/.openface/witnesses.json)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.Usage()
			return nil
		}
		return err
	}

	resolvedPath := resolveEffectiveTrustStorePath(*storePath)
	entries, err := manifest.ListEffectiveWitnesses(*storePath)
	if err != nil {
		return err
	}

	if *asJSON {
		enc := json.NewEncoder(out)
		enc.SetIndent("", "  ")
		return enc.Encode(map[string]any{
			"store_path": resolvedPath,
			"count":      len(entries),
			"witnesses":  entries,
		})
	}

	builtInCount := 0
	userCount := 0
	for _, e := range entries {
		if e.BuiltIn {
			builtInCount++
		} else {
			userCount++
		}
	}

	fmt.Fprintf(out, "OpenFace Trusted Ed25519 Witnesses (%d total: %d built-in, %d user)\n", len(entries), builtInCount, userCount)
	fmt.Fprintf(out, "Trust store: %s\n", resolvedPath)
	for _, e := range entries {
		src := "user    "
		if e.BuiltIn {
			src = "built-in"
		}
		label := strings.TrimSpace(e.Label)
		if label == "" {
			label = "(unlabeled)"
		}
		extra := ""
		if !e.BuiltIn && !e.AddedAt.IsZero() {
			extra = "  added " + e.AddedAt.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(out, "  [%s] %-24s  %s%s\n", src, label, e.PublicKeyHex, extra)
	}
	return nil
}

func cmdTrustAdd(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("trust add", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	label := fs.String("label", "", "Optional human-readable label for this witness key")
	storePath := fs.String("store", "", "Optional witness trust store JSON path (default ~/.openface/witnesses.json)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.Usage()
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: openface trust add <64-char-ed25519-pubkey-hex> [--label <name>] [--store <path>]")
	}

	pubHex := strings.TrimSpace(fs.Arg(0))
	entry, err := manifest.AddUserWitness(*storePath, pubHex, *label)
	if err != nil {
		return err
	}
	resolvedPath := resolveEffectiveTrustStorePath(*storePath)
	lbl := entry.Label
	if lbl == "" {
		lbl = "(unlabeled)"
	}
	fmt.Fprintf(out, "[OK] Added trusted Ed25519 witness %s (%s) to %s\n", lbl, entry.PublicKeyHex, resolvedPath)
	return nil
}

func cmdTrustRemove(args []string, out io.Writer) error {
	fs := flag.NewFlagSet("trust rm", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	storePath := fs.String("store", "", "Optional witness trust store JSON path (default ~/.openface/witnesses.json)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.SetOutput(out)
			fs.Usage()
			return nil
		}
		return err
	}
	if fs.NArg() != 1 {
		return fmt.Errorf("usage: openface trust rm <pubkey_hex_or_label> [--store <path>]")
	}

	target := strings.TrimSpace(fs.Arg(0))
	removed, err := manifest.RemoveUserWitness(*storePath, target)
	if err != nil {
		return err
	}
	if !removed {
		return fmt.Errorf("no user-added trusted witness matched %q", target)
	}
	resolvedPath := resolveEffectiveTrustStorePath(*storePath)
	fmt.Fprintf(out, "[OK] Removed user-added witness %q from %s\n", target, resolvedPath)
	return nil
}
