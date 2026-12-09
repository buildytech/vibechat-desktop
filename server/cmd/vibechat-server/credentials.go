package main

import (
	"fmt"
	"io"
	"os"
	"os/user"
	"sort"
	"strconv"

	"github.com/buildytech/vibechat-desktop/server/internal/credentials"
)

// credentialsCmd: `vibechat-server credentials list` | `vibechat-server credentials import <envfile>` (root). import
// moves the VIBECHAT_*_KEY lines of an EnvironmentFile (the old /etc/vibechat/pi.env) into one 0600 file per key in
// /etc/vibechat/credentials, owned by the service user; it prints names only. Remove the EnvironmentFile= drop-in and
// restart the service afterwards (the server reads the folder at start).
func credentialsCmd(args []string, stdout, stderr io.Writer) int {
	switch {
	case len(args) == 1 && args[0] == "list":
		s, problems := credentials.Load(credentials.Dirs(serverPaths(os.Getenv).data)...)
		for _, p := range problems {
			fmt.Fprintln(stderr, p)
		}
		fmt.Fprintln(stdout, "provider credentials:", s.Describe())
		return 0
	case len(args) == 2 && args[0] == "import":
		raw, err := os.ReadFile(args[1])
		if err != nil {
			fmt.Fprintln(stderr, "credentials:", err)
			return 1
		}
		keys, err := credentials.ParseEnvFile(raw)
		if err != nil {
			fmt.Fprintf(stderr, "credentials: %s: %v\n", args[1], err)
			return 1
		}
		if len(keys) == 0 {
			fmt.Fprintf(stdout, "credentials: no VIBECHAT_*_KEY in %s\n", args[1])
			return 0
		}
		uid, gid := -1, -1
		if u, err := user.Lookup("vibechat"); err == nil {
			uid, _ = strconv.Atoi(u.Uid)
			gid, _ = strconv.Atoi(u.Gid)
		}
		if err := os.MkdirAll(credentials.Dir, 0o750); err != nil {
			fmt.Fprintln(stderr, "credentials:", err)
			return 1
		}
		if uid >= 0 {
			_ = os.Chown(credentials.Dir, 0, gid)
			_ = os.Chmod(credentials.Dir, 0o750)
		}
		names := make([]string, 0, len(keys))
		for n := range keys {
			names = append(names, n)
		}
		sort.Strings(names)
		for _, n := range names {
			if err := credentials.Write(credentials.Dir, n, keys[n], uid, gid); err != nil {
				fmt.Fprintf(stderr, "credentials: %s: %v\n", n, err)
				return 1
			}
			fmt.Fprintf(stdout, "credentials: %s -> %s/%s (0600)\n", n, credentials.Dir, n)
		}
		fmt.Fprintf(stdout, "Now remove the EnvironmentFile= line that loads %s from the service, delete that file and restart vibechat-server.\n", args[1])
		return 0
	}
	fmt.Fprintln(stderr, "usage: vibechat-server credentials list | credentials import <envfile>")
	return 2
}
