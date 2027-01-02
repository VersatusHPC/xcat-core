package main

import (
	"flag"
	"strings"
)

// serveFlags returns the serve flags of the command line as -name=value.
func serveFlags(fs *flag.FlagSet) []string {
	var args []string
	fs.Visit(func(f *flag.Flag) { args = append(args, "-"+f.Name+"="+f.Value.String()) })
	return args
}

// serveUnit renders the systemd unit that runs bin serve args.
func serveUnit(bin string, args []string) string {
	return "[Service]\nExecStart=" + strings.Join(append([]string{bin, "serve"}, args...), " ") + "\n"
}
