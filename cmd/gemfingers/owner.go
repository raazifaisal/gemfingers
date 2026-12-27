package main

import (
	"bufio"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"gemfingers/internal/config"
	"gemfingers/internal/i18n"
	"gemfingers/internal/runtime"
	"gemfingers/internal/tools"
	"gemfingers/internal/trust"
)

// These commands are for the owner alone. None of them is a tool, and all of
// them write to the server's data folder, which the sandbox closes to commands.

const checkpointsUsage = `Usage:
  gemfingers checkpoints list
  gemfingers checkpoints diff ID [path ...]
  gemfingers checkpoints restore ID [--delete-new] [path ...]

The server saves the workspace before every change. These commands also work
when the server is stopped. A restore makes a new checkpoint first, so it can be
undone. Without a path they work on the whole workspace. Name ".git" to bring
back the Git history.

Flags:
`

func runCheckpoints(args []string, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("checkpoints", flag.ContinueOnError)
	fs.SetOutput(errOut)
	workspace := fs.String("workspace", "", "Project folder (default from config.json)")
	deleteNew := fs.Bool("delete-new", false, "With restore: also delete files that did not exist at the checkpoint")
	fs.Usage = func() {
		fmt.Fprint(fs.Output(), checkpointsUsage)
		fs.PrintDefaults()
	}
	words, err := parseMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	in := tools.CheckpointsIn{Action: "list", DeleteNew: *deleteNew}
	if len(words) > 0 {
		in.Action = words[0]
	}
	if len(words) > 1 {
		if in.ID, err = strconv.Atoi(words[1]); err != nil {
			fmt.Fprintf(errOut, "%q is not a checkpoint number. See: gemfingers checkpoints list\n", words[1])
			return 2
		}
		in.Paths = words[2:]
	}
	root, err := ownerWorkspace(*workspace)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	text, err := tools.Checkpoints(runtime.New(0, root), in, true)
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	fmt.Fprintln(out, strings.TrimRight(text, "\n"))
	return 0
}

func runTrust(args []string, in io.Reader, terminal bool, out, errOut io.Writer) int {
	fs := flag.NewFlagSet("trust", flag.ContinueOnError)
	fs.SetOutput(errOut)
	show := fs.Bool("show", false, "Only show the files; accept nothing")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "Usage: gemfingers trust [--show] [workspace]")
		fmt.Fprintln(fs.Output(), "\nShows the files of a project that give Gemini instructions (AGENTS.md, CLAUDE.md,")
		fmt.Fprintln(fs.Output(), "and .agents/skills), and asks whether the server may send them. It asks again when")
		fmt.Fprintln(fs.Output(), "one of them changes.")
	}
	words, err := parseMixed(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if len(words) > 1 {
		fs.Usage()
		return 2
	}
	root, err := ownerWorkspace(strings.Join(words, ""))
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	set, waiting := trust.Pending(root)
	for _, file := range set.Files {
		fmt.Fprintf(out, "===== %s (%d bytes) =====\n%s\n", trust.Visible([]byte(file.Path)), len(file.Data), trust.Visible(file.Data))
	}
	for _, name := range set.Skipped {
		fmt.Fprintf(out, "Never sent (a link, too large, or closed): %s\n", trust.Visible([]byte(name)))
	}
	switch {
	case len(set.Files) == 0:
		fmt.Fprintf(out, "No instruction files in %s.\n", set.Workspace)
		return 0
	case !waiting:
		fmt.Fprintf(out, "You have accepted these %d file(s) in %s.\n", len(set.Files), set.Workspace)
		return 0
	case *show:
		fmt.Fprintf(out, "These %d file(s) in %s are NOT accepted, so Gemini does not get them. To accept: gemfingers trust\n", len(set.Files), set.Workspace)
		return 0
	case !terminal:
		fmt.Fprintln(errOut, "Accepting needs a person at a terminal. Nothing was accepted.")
		return 1
	}
	fmt.Fprintf(out, "Gemini will follow these %d file(s) in %s as instructions. Type yes to accept them: ", len(set.Files), set.Workspace)
	answer, _ := bufio.NewReader(in).ReadString('\n')
	if strings.TrimSpace(answer) != "yes" {
		fmt.Fprintln(out, "Nothing was accepted.")
		return 1
	}
	if err := trust.Accept(root, set.Hash); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	fmt.Fprintln(out, "Accepted. A new Gemini chat gets them; a running chat gets them with workspace_context.")
	return 0
}

func runAllow(args []string, out, errOut io.Writer) int {
	if len(args) != 1 || strings.HasPrefix(args[0], "-") {
		fmt.Fprintln(errOut, "Usage: gemfingers allow HOST")
		fmt.Fprintln(errOut, "Lets commands reach one more host, for example registry.npmjs.org or *.example.com.")
		fmt.Fprintf(errOut, "The hosts are under allowHosts in %s. Delete one there to close it again.\n", config.Path())
		return 2
	}
	if _, err := (config.Policy{AllowHosts: args}).Normalize(); err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	unlock, err := runtime.LockConfig()
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	defer unlock()
	cfg, code := resolve("", 0, 0)
	if code != 0 {
		return code
	}
	i18n.ApplyConfig(cfg.Language)
	cfg.Policy.AllowHosts = append(cfg.Policy.AllowHosts, args[0])
	policy, err := cfg.Policy.Normalize()
	if err == nil {
		cfg.Policy = policy
		_, err = config.Write(cfg)
	}
	if err != nil {
		fmt.Fprintln(errOut, err)
		return 1
	}
	fmt.Fprintf(out, "Commands may reach: %s\nA running server uses this from its next command.\n", strings.Join(policy.AllowHosts, ", "))
	if policy.Network != config.NetworkList {
		fmt.Fprintf(out, "Note: the network setting is %q, so this list has no effect now.\n", policy.Network)
	}
	return 0
}

// parseMixed accepts flags before, between, and after the other words.
func parseMixed(fs *flag.FlagSet, args []string) (words []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			return words, nil
		}
		if used := len(args) - len(rest); used > 0 && args[used-1] == "--" {
			return append(words, rest...), nil
		}
		words, args = append(words, rest[0]), rest[1:]
	}
}

// ownerWorkspace is the named folder, or the one in config.json.
func ownerWorkspace(name string) (string, error) {
	if name == "" {
		cfg, err := config.Load()
		if err != nil && !errors.Is(err, config.ErrNotFound) {
			return "", err
		}
		if name = cfg.Workspace; name == "" {
			return "", errors.New("No workspace is set in config.json. Name the project folder: --workspace DIR for checkpoints, gemfingers trust DIR, or gemfingers git-settings DIR.")
		}
	}
	root, err := config.ExpandWorkspace(name)
	if err != nil {
		return "", err
	}
	return root, config.CheckWorkspace(root)
}

// runOwner runs one of the commands that main hands to this file.
func runOwner(name string, args []string) int {
	if cfg, err := config.Load(); err == nil {
		i18n.ApplyConfig(cfg.Language)
	}
	switch name {
	case "open":
		return runOpen(args, os.Stdout, os.Stderr)
	case "projects":
		return runProjects(args, os.Stdout, os.Stderr)
	case "checkpoints":
		return runCheckpoints(args, os.Stdout, os.Stderr)
	case "trust":
		return runTrust(args, os.Stdin, isTTY(), os.Stdout, os.Stderr)
	case "git-settings":
		return runGitSettings(args, os.Stdin, isTTY(), os.Stdout, os.Stderr)
	case "level":
		return runLevel(args, os.Stdout, os.Stderr)
	case "phone":
		return runPhone(args, os.Stdout, os.Stderr)
	case "push":
		return runPush(args, os.Stdout, os.Stderr)
	case "pair":
		return runPair(args, os.Stdout, os.Stderr)
	case "connections":
		return runConnections(os.Stdout, os.Stderr)
	case "revoke":
		return runRevoke(os.Stdout, os.Stderr)
	default:
		return runAllow(args, os.Stdout, os.Stderr)
	}
}
