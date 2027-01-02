package main

import (
	"flag"
	"path/filepath"
	"strings"
)

// pathFlags hold file or directory paths. systemd starts a service in /, so a relative
// path in the unit would name a file under /.
var pathFlags = map[string]bool{"o": true, "kubespray-dir": true, "tls-cert": true, "tls-key": true,
	"tokens": true, "state-dir": true, "xcat-home": true}

// relativeDefaults are the path flags whose default is relative. serveFlags always
// writes them, so the unit names the same files as serve run from the current directory.
var relativeDefaults = []string{"o", "kubespray-dir"}

/*
serveFlags returns the flags given on the command line as -name=value, plus the path
flags with a relative default. Paths are made absolute against the current directory.
-ansible-playbook stays a bare name when it has no slash: serve looks it up in PATH.
*/
func serveFlags(fs *flag.FlagSet) []string {
	seen := map[string]bool{}
	var args []string
	add := func(f *flag.Flag) {
		v := f.Value.String()
		if pathFlags[f.Name] || (f.Name == "ansible-playbook" && strings.Contains(v, "/")) {
			if abs, err := filepath.Abs(v); err == nil {
				v = abs
			}
		}
		seen[f.Name] = true
		args = append(args, "-"+f.Name+"="+v)
	}
	fs.Visit(add)
	for _, n := range relativeDefaults {
		if f := fs.Lookup(n); f != nil && !seen[n] {
			add(f)
		}
	}
	return args
}

// systemdWord quotes s as one ExecStart word. systemd expands % specifiers and $
// variables inside double quotes, so both are doubled.
func systemdWord(s string) string {
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`)
	return `"` + r.Replace(s) + `"`
}

/*
serveUnit renders the persistent systemd unit that runs bin serve args.
The unit is enabled for multi-user.target and restarts serve when it exits with an
error. A clean stop (SIGTERM) leaves running operations Interrupted, as before.
*/
func serveUnit(bin string, args []string) string {
	words := []string{systemdWord(bin), "serve"}
	for _, a := range args {
		words = append(words, systemdWord(a))
	}
	return "# Written by xcat-k8s serve-unit.\n" +
		"[Unit]\n" +
		"Description=xcat-k8s infrastructure API\n" +
		"Wants=network-online.target xcatd.service\n" +
		"After=network-online.target xcatd.service\n" +
		"\n[Service]\n" +
		"ExecStart=" + strings.Join(words, " ") + "\n" +
		"Restart=on-failure\n" +
		"RestartSec=5\n" +
		"\n[Install]\n" +
		"WantedBy=multi-user.target\n"
}
