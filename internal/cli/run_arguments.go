package cli

import (
	"fmt"
	"strings"
)

// SplitRun reads a run's words as runCmd does: its --workdir, whether it
// asked for a terminal, whether it gave VM options, and the command.
func SplitRun(args []string) (workdir string, tty, vmOptions bool, command []string, err error) {
	workdir, args, err = TakeWorkdir(args)
	if err != nil {
		return "", false, false, nil, err
	}
	opts := newVMOpts()
	command, tty, err = opts.split(args)
	// --repair only authorizes remounting a lost share by restarting a Lima
	// VM. A container run has no such restart, so the flag alone is not a
	// VM option that run must reject.
	ignored := newVMOpts()
	ignored.Repair = opts.Repair
	return workdir, tty, opts != ignored, command, err
}

// TakeWorkdir removes `--workdir DIR` (or --workdir=DIR) from the options of
// a run, the words before its command, and returns DIR: "" when not given.
// DIR is a directory in the VM, so it must be an absolute POSIX path.
func TakeWorkdir(args []string) (workdir string, rest []string, err error) {
	rest = make([]string, 0, len(args))
	given := false
	for i := 0; i < len(args); i++ {
		a := args[i]
		var probe VMOpts
		if n, err := probe.take(args[i:]); err != nil {
			return "", nil, err
		} else if n > 0 {
			rest = append(rest, args[i:i+n]...)
			i += n - 1
			continue
		}
		value, ok := "", false
		switch {
		case a == "--tty":
			rest = append(rest, a)
			continue
		case a == "--workdir":
			if i+1 >= len(args) {
				return "", nil, fmt.Errorf("--workdir needs a directory in the VM")
			}
			value, ok = args[i+1], true
			i++
		case strings.HasPrefix(a, "--workdir="):
			value, ok = strings.TrimPrefix(a, "--workdir="), true
		}
		if !ok {
			// "--" or the command: everything from here is the command's.
			return workdir, append(rest, args[i:]...), nil
		}
		if given {
			return "", nil, fmt.Errorf("--workdir given more than once")
		}
		if !strings.HasPrefix(value, "/") || strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return "", nil, fmt.Errorf("--workdir must be an absolute directory in the VM (got: '%s')", value)
		}
		workdir, given = value, true
	}
	return workdir, rest, nil
}

// TakeRunFlag removes a boolean flag, such as a caller's own --here, from the
// options of a run (the words before its command) and reports whether it was
// given. Words from the command on are left alone.
func TakeRunFlag(args []string, flag string) (given bool, rest []string, err error) {
	rest = make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		a := args[i]
		var probe VMOpts
		if n, err := probe.take(args[i:]); err != nil {
			return false, nil, err
		} else if n > 0 {
			rest = append(rest, args[i:i+n]...)
			i += n - 1
			continue
		}
		switch {
		case a == flag:
			given = true
		case a == "--tty" || strings.HasPrefix(a, "--workdir="):
			rest = append(rest, a)
		case a == "--workdir" && i+1 < len(args):
			rest = append(rest, a, args[i+1])
			i++
		default:
			// "--" or the command: everything from here is the command's.
			return given, append(rest, args[i:]...), nil
		}
	}
	return given, rest, nil
}
