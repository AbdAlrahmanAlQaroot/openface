package main

import (
	"flag"
	"fmt"
	"strings"
)

func cmdCompletion(args []string) error {
	fs := flag.NewFlagSet("completion", flag.ExitOnError)
	if err := parseFlagsFlexible(fs, args); err != nil {
		return err
	}
	if fs.NArg() == 0 {
		printCompletionUsage()
		return nil
	}
	shell := strings.ToLower(strings.TrimSpace(fs.Arg(0)))
	script, err := generateCompletionScript(shell)
	if err != nil {
		return err
	}
	fmt.Print(script)
	return nil
}

func printCompletionUsage() {
	fmt.Print(`openface completion — Generate shell completion scripts

Usage:
  openface completion <bash|zsh|fish|powershell>

Examples:
  Bash:
    source <(openface completion bash)
    openface completion bash > /usr/local/etc/bash_completion.d/openface

  Zsh:
    openface completion zsh > "${fpath[1]}/_openface"

  Fish:
    openface completion fish > ~/.config/fish/completions/openface.fish

  PowerShell:
    openface completion powershell | Out-String | Invoke-Expression
`)
}

var allCompletionCommands = []string{
	"pull", "ui", "search", "find", "resolve", "dedupe", "doctor",
	"update", "upgrade", "completion", "version",
	"seed", "daemon", "status", "cross-seed", "seed-hf-cache",
	"serve", "pack", "verify", "co-sign", "publish", "index-hf",
	"worker", "mirror-sync", "dht-backfill", "syndicate", "keygen",
}

var completionSubcommandFlags = map[string][]string{
	"pull":          {"--repo", "--type", "--subset", "--catalog", "--api", "--out", "--hf-cache", "--concurrency", "--mode", "--p2p", "--http", "--no-p2p", "--dht", "--no-dht", "--nostr", "--nostr-relays", "--nostr-pubkey", "--allow-nostr-webseeds", "--include", "--include-case-sensitive", "--file", "--catalog-only", "--revision", "--rev", "--no-clobber-ref", "--latency-pad", "--seed", "--no-seed", "--trusted-witnesses", "--allow-unverified", "--verify-hf", "--ollama", "--ollama-name", "--hf-token"},
	"ui":            {"--addr", "--api", "--home", "--data-dir", "--trusted-witnesses", "--allow-unverified", "--no-open"},
	"search":        {"--api", "--catalog", "--type", "--official", "--tier", "--limit", "--refresh", "--offline", "--json", "--trusted-witnesses", "--allow-unverified"},
	"find":          {"--api", "--catalog", "--refresh", "--offline", "--json", "--trusted-witnesses", "--allow-unverified"},
	"resolve":       {"--type", "--subset", "--api", "--catalog", "--dht", "--nostr", "--nostr-relays", "--nostr-pubkey", "--allow-nostr-webseeds", "--timeout", "--json", "--trusted-witnesses", "--allow-unverified"},
	"dedupe":        {"--dir", "--cache-dir", "--min-size", "--apply", "--json"},
	"doctor":        {"--api", "--catalog", "--home", "--cache-dir", "--dir", "--trusted-witnesses", "--timeout", "--offline", "--json"},
	"update":        {"--check", "--version", "--all", "--signing-keys", "--require-signed", "--quiet"},
	"upgrade":       {"--check", "--version", "--all", "--signing-keys", "--require-signed", "--quiet"},
	"completion":    {"bash", "zsh", "fish", "powershell"},
	"seed":          {"on", "off", "pause", "status", "rm", "run", "--home", "--api", "--region", "--port", "--listen-port", "--max-upload", "--latency-pad", "--autostart", "--keep-autostart"},
	"daemon":        {"on", "off", "pause", "status", "rm", "run", "--home", "--api", "--region", "--port", "--listen-port", "--max-upload", "--latency-pad", "--autostart", "--keep-autostart"},
	"status":        {"--home", "--data-dir", "--json", "--markdown"},
	"cross-seed":    {"--dir", "--auto", "--api", "--catalog", "--seed", "--daemon", "--home", "--qbt-url", "--qbt-user", "--qbt-pass", "--transmission-url", "--transmission-user", "--transmission-pass", "--remote-save-dir", "--stage-mode", "--bt-category", "--refresh", "--follow-symlinks", "--json", "--stage-dir", "--listen-port", "--port", "--max-upload", "--latency-pad", "--peer-id", "--region", "--trusted-witnesses", "--allow-unverified"},
	"seed-hf-cache": {"--cache-dir", "--dir", "--out", "--api", "--webseed-gateway", "--seed", "--auto-submit", "--sync-interval", "--include-unverified", "--listen-port", "--port", "--latency-pad", "--peer-id", "--region", "--publish", "--publish-token", "--trusted-witnesses", "--allow-unverified", "--sign-key", "--witness-id", "--dry-run", "--hash-cache", "--no-hash-cache"},
	"serve":         {"--addr", "--catalog", "--api", "--cache-dir", "--concurrency", "--p2p", "--latency-pad", "--trusted-witnesses", "--allow-unverified", "--hf-token"},
	"pack":          {"--dir", "--repo", "--type", "--rev", "--revision", "--license", "--tier", "--webseed", "--out", "--sign-key", "--witness-id", "--publish", "--publish-token"},
	"verify":        {"--torrent", "--manifest", "--dir", "--trusted-witnesses", "--allow-unverified"},
	"co-sign":       {"--repo", "--type", "--subset", "--api", "--sign-key", "--witness-id", "--dir", "--from-hf", "--hf-token", "--trusted-witnesses", "--allow-unverified", "--dry-run"},
	"publish":       {"--manifest", "--torrent", "--api", "--publish-token"},
	"index-hf":      {"--repo", "--type", "--rev", "--revision", "--tier", "--include-prefix", "--subset", "--max-archive-size", "--part", "--out", "--publish", "--publish-token", "--webseed-gateway", "--hf-token", "--sign-key", "--witness-id", "--hashing-threads", "--checkpoint-dir"},
	"worker":        {"--api", "--webseed-gateway", "--worker-id", "--witness-id", "--sign-key", "--publish-token", "--hf-token", "--max-repo-size", "--hashing-threads", "--checkpoint-dir", "--poll-seconds", "--once"},
	"mirror-sync":   {"--upstream", "--api", "--data-dir", "--with-torrents", "--trusted-witnesses", "--allow-unverified"},
	"dht-backfill":  {"--api", "--publish-token", "--sign-key", "--force", "--dry-run", "--trusted-witnesses", "--allow-unverified"},
	"syndicate":     {"nostr", "--api", "--sign-key", "--relays", "--publish-api", "--publish-token", "--dedup-file", "--tier", "--official", "--dry-run", "--limit", "--allow-insecure-relay", "--trusted-witnesses", "--allow-unverified"},
	"keygen":        {"--out"},
}

func generateCompletionScript(shell string) (string, error) {
	switch shell {
	case "bash":
		return renderBashCompletion(), nil
	case "zsh":
		return renderZshCompletion(), nil
	case "fish":
		return renderFishCompletion(), nil
	case "powershell", "pwsh":
		return renderPowerShellCompletion(), nil
	default:
		return "", fmt.Errorf("unsupported shell %q (expected: bash, zsh, fish, powershell)", shell)
	}
}

func renderBashCompletion() string {
	var b strings.Builder
	b.WriteString("# bash completion for openface\n")
	b.WriteString("_openface_completions() {\n")
	b.WriteString("  local cur prev cmd\n")
	b.WriteString("  cur=\"${COMP_WORDS[COMP_CWORD]}\"\n")
	b.WriteString("  prev=\"${COMP_WORDS[COMP_CWORD-1]}\"\n")
	b.WriteString("  if [[ ${COMP_CWORD} -eq 1 ]]; then\n")
	fmt.Fprintf(&b, "    COMPREPLY=( $(compgen -W \"%s\" -- \"${cur}\") )\n", strings.Join(allCompletionCommands, " "))
	b.WriteString("    return 0\n")
	b.WriteString("  fi\n")
	b.WriteString("  cmd=\"${COMP_WORDS[1]}\"\n")
	b.WriteString("  if [[ \"${prev}\" == \"--mode\" ]]; then\n")
	b.WriteString("    COMPREPLY=( $(compgen -W \"auto p2p http\" -- \"${cur}\") )\n")
	b.WriteString("    return 0\n")
	b.WriteString("  fi\n")
	b.WriteString("  if [[ \"${prev}\" == \"--type\" ]]; then\n")
	b.WriteString("    COMPREPLY=( $(compgen -W \"model dataset\" -- \"${cur}\") )\n")
	b.WriteString("    return 0\n")
	b.WriteString("  fi\n")
	b.WriteString("  case \"${cmd}\" in\n")
	for _, cmd := range allCompletionCommands {
		if opts, ok := completionSubcommandFlags[cmd]; ok {
			fmt.Fprintf(&b, "    %s)\n      COMPREPLY=( $(compgen -W \"%s\" -- \"${cur}\") )\n      return 0\n      ;;\n", cmd, strings.Join(opts, " "))
		}
	}
	b.WriteString("  esac\n")
	b.WriteString("}\n")
	b.WriteString("complete -F _openface_completions openface\n")
	return b.String()
}

func renderZshCompletion() string {
	var b strings.Builder
	b.WriteString("#compdef openface\n\n")
	b.WriteString("_openface() {\n")
	b.WriteString("  local -a commands\n")
	b.WriteString("  commands=(\n")
	descriptions := map[string]string{
		"pull":          "Download verified model or dataset via P2P or 16x WebSeeds",
		"ui":            "Launch interactive local web app",
		"search":        "Search verified OpenFace catalog",
		"find":          "Reverse-identify a local file or SHA-256",
		"resolve":       "Resolve a repo via HTTPS mirrors or BEP-44 DHT",
		"dedupe":        "Hardlink duplicate model blobs in HF cache",
		"doctor":        "Run environment and connectivity diagnostics",
		"update":        "Self-upgrade openface via verified GitHub Releases",
		"upgrade":       "Alias for update",
		"completion":    "Generate shell completion script",
		"version":       "Print version information",
		"seed":          "Manage zero-copy background seeding daemon",
		"daemon":        "Alias for seed",
		"status":        "Display local upload/download impact stats",
		"cross-seed":    "Scan local model caches and cross-seed by SHA-256",
		"seed-hf-cache": "Scan HF hub cache and seed verified snapshots",
		"serve":         "Start drop-in HF_ENDPOINT local proxy",
		"pack":          "Pack a local directory into Hybrid BT v1+v2 torrent",
		"verify":        "Verify torrent infohashes, witnesses, and SHA-256",
		"co-sign":       "Independently re-hash and co-sign a manifest",
		"publish":       "Publish signed manifest and torrent to catalog API",
		"index-hf":      "Zero-disk streaming Hugging Face indexer",
		"worker":        "Run distributed witness indexer worker",
		"mirror-sync":   "Clone OpenFace catalog snapshot for mirroring",
		"dht-backfill":  "Sign and upload pre-signed BEP-44 DHT records",
		"syndicate":     "Sign and broadcast NIP-35 Nostr archive events locally",
		"keygen":        "Generate an Ed25519 witness keypair",
	}
	for _, cmd := range allCompletionCommands {
		fmt.Fprintf(&b, "    '%s:%s'\n", cmd, descriptions[cmd])
	}
	b.WriteString("  )\n")
	b.WriteString("  if (( CURRENT == 2 )); then\n")
	b.WriteString("    _describe 'command' commands\n")
	b.WriteString("    return\n")
	b.WriteString("  fi\n")
	b.WriteString("  case \"${words[2]}\" in\n")
	for _, cmd := range allCompletionCommands {
		if opts, ok := completionSubcommandFlags[cmd]; ok {
			fmt.Fprintf(&b, "    %s)\n      compadd -- %s\n      ;;\n", cmd, strings.Join(opts, " "))
		}
	}
	b.WriteString("  esac\n")
	b.WriteString("}\n")
	b.WriteString("if [ \"$funcstack[1]\" = \"_openface\" ]; then _openface \"$@\"; else compdef _openface openface; fi\n")
	return b.String()
}

func renderFishCompletion() string {
	var b strings.Builder
	b.WriteString("# fish completion for openface\n")
	b.WriteString("complete -c openface -f\n")
	for _, cmd := range allCompletionCommands {
		fmt.Fprintf(&b, "complete -c openface -n \"__fish_use_subcommand\" -a \"%s\"\n", cmd)
	}
	for _, cmd := range allCompletionCommands {
		opts, ok := completionSubcommandFlags[cmd]
		if !ok {
			continue
		}
		for _, opt := range opts {
			if strings.HasPrefix(opt, "--") {
				flagName := strings.TrimPrefix(opt, "--")
				fmt.Fprintf(&b, "complete -c openface -n \"__fish_seen_subcommand_from %s\" -l \"%s\"\n", cmd, flagName)
			} else {
				fmt.Fprintf(&b, "complete -c openface -n \"__fish_seen_subcommand_from %s\" -a \"%s\"\n", cmd, opt)
			}
		}
	}
	return b.String()
}

func renderPowerShellCompletion() string {
	var b strings.Builder
	b.WriteString("# PowerShell completion for openface\n")
	b.WriteString("Register-ArgumentCompleter -Native -CommandName openface -ScriptBlock {\n")
	b.WriteString("  param($wordToComplete, $commandAst, $cursorPosition)\n")
	b.WriteString("  $tokens = $commandAst.CommandElements | ForEach-Object { $_.Extent.Text }\n")
	fmt.Fprintf(&b, "  $commands = @('%s')\n", strings.Join(allCompletionCommands, "', '"))
	b.WriteString("  if ($tokens.Count -le 2 -and ($tokens.Count -eq 1 -or $wordToComplete -ne '')) {\n")
	b.WriteString("    $commands | Where-Object { $_ -like \"$wordToComplete*\" } | ForEach-Object {\n")
	b.WriteString("      [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)\n")
	b.WriteString("    }\n")
	b.WriteString("    return\n")
	b.WriteString("  }\n")
	b.WriteString("  $sub = $tokens[1]\n")
	b.WriteString("  $flagMap = @{\n")
	for _, cmd := range allCompletionCommands {
		if opts, ok := completionSubcommandFlags[cmd]; ok {
			fmt.Fprintf(&b, "    '%s' = @('%s')\n", cmd, strings.Join(opts, "', '"))
		}
	}
	b.WriteString("  }\n")
	b.WriteString("  if ($flagMap.ContainsKey($sub)) {\n")
	b.WriteString("    $flagMap[$sub] | Where-Object { $_ -like \"$wordToComplete*\" } | ForEach-Object {\n")
	b.WriteString("      [System.Management.Automation.CompletionResult]::new($_, $_, 'ParameterValue', $_)\n")
	b.WriteString("    }\n")
	b.WriteString("  }\n")
	b.WriteString("}\n")
	return b.String()
}
