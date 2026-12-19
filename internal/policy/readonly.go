package policy

import (
	"regexp"
	"strings"
)

// readers are the programs an agent that works read-only may run, each with
// a check of its arguments ("" when they only read). Everything else is
// refused: a list of what writes can never be complete (sh -c, python -c,
// xargs, busybox, make, npm and every build tool run arbitrary code), a list
// of what reads can.
var readers = map[string]func(args []string) string{
	"ls": nil, "cat": nil, "head": nil, "tail": nil, "grep": nil, "wc": nil, "jq": nil,
	"pwd": nil, "echo": nil, "stat": nil, "file": nil, "diff": nil, "tree": nil, "du": nil,
	"rg": func(args []string) string {
		return flagIn(args, "rg runs programs with --pre", "--pre")
	},
	"find": func(args []string) string {
		for _, a := range args {
			switch a {
			case "-delete", "-exec", "-execdir", "-ok", "-okdir", "-fprint", "-fprint0", "-fprintf", "-fls":
				return "find " + a + " changes files or runs programs"
			}
		}
		return ""
	},
	"git": func(args []string) string {
		if len(args) == 0 {
			return "git without a subcommand"
		}
		switch args[0] {
		case "status", "log", "diff", "show", "blame":
		default:
			return "git " + args[0] + " is not one of status, log, diff, show, blame"
		}
		return flagIn(args, "git --output writes a file", "--output")
	},
	"go": func(args []string) string {
		if len(args) == 0 {
			return "go without a subcommand"
		}
		switch args[0] {
		case "vet":
			return ""
		case "test":
			run := false
			for _, a := range args[1:] {
				run = run || a == "-run" || strings.HasPrefix(a, "-run=")
			}
			if !run {
				return "go test needs -run"
			}
			return flagIn(args, "go test writes a file with this flag", "-o", "-c", "-coverprofile", "-cpuprofile", "-memprofile", "-blockprofile", "-mutexprofile", "-trace", "-outputdir")
		}
		return "go " + args[0] + " is not vet or test"
	},
	"sort": func(args []string) string {
		return flagIn(args, "sort -o writes a file", "-o", "--output")
	},
	"sed": func(args []string) string {
		for _, a := range args {
			if a == "--in-place" || strings.HasPrefix(a, "--in-place=") || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a, "i")) {
				return "sed edits files in place"
			}
			if !strings.HasPrefix(a, "-") && sedWrites.MatchString(a) {
				return "sed may write a file or run a command (w, W or e)"
			}
		}
		return ""
	},
	"awk": func(args []string) string {
		for i, a := range args {
			if a == "--inplace" || (a == "-i" && i+1 < len(args) && args[i+1] == "inplace") || a == "-iinplace" {
				return "awk edits files in place"
			}
			if !strings.HasPrefix(a, "-") && strings.ContainsAny(a, ">|") || strings.Contains(a, "system") {
				return "awk may write a file or run a command"
			}
		}
		return ""
	},
}

// sedWrites finds the commands and flags of a sed script that write a file
// (w, W) or run one (e). It errs on the side of refusing.
var sedWrites = regexp.MustCompile(`(^|[;{}\n])\s*[0-9,$]*\s*[wWe](\s|$)|/[gpiImM0-9]*[we](\s|$|;|})`)

// flagIn returns why if args hold one of the flags (alone or as -flag=value).
func flagIn(args []string, why string, flags ...string) string {
	for _, a := range args {
		for _, f := range flags {
			if a == f || strings.HasPrefix(a, f+"=") {
				return why
			}
		}
	}
	return ""
}

// binDirs are where a reader may be named by its path; any other path may
// be a program of the project that only has a reader's name.
var binDirs = []string{"/bin/", "/usr/bin/", "/usr/local/bin/"}

// readOnlyRefuses says why an agent that works read-only may not run a
// command ("" when it may): only the readers above, with arguments that
// only read, no redirect into a file and nothing the parser cannot follow.
func readOnlyRefuses(info ShellInfo) string {
	if info.Complex {
		return "it is not a plain command (" + info.ComplexReason + ")"
	}
	for _, s := range info.Segments {
		if len(s.Words) == 0 {
			continue
		}
		for _, rd := range s.Redirects {
			if rd != "/dev/null" && !strings.EqualFold(rd, "nul") && !strings.HasPrefix(rd, "&") {
				return "it redirects to or from a file"
			}
		}
		if f := strings.Fields(s.Raw); len(f) > 0 && f[0] != s.Words[0] && strings.Contains(f[0], "=") {
			return "it sets variables for the command"
		}
		w := s.Words[0]
		if strings.ContainsAny(w, `/\`) {
			ok := false
			for _, d := range binDirs {
				ok = ok || (strings.HasPrefix(w, d) && !strings.Contains(w[len(d):], "/"))
			}
			if !ok {
				return w + " is not a reader in a system directory"
			}
		}
		name := strings.TrimSuffix(strings.ToLower(CommandName(w)), ".exe")
		check, ok := readers[name]
		if !ok {
			return name + " is not one of the commands that only read"
		}
		if check != nil {
			if why := check(s.Words[1:]); why != "" {
				return why
			}
		}
	}
	return ""
}
