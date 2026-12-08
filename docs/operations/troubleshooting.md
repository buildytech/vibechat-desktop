# Troubleshooting

## Go build killed (out of memory)

**Symptom.** A Go or templ project's preview stays on "building" and then fails; `build.log` ends with
`signal: killed` or stops in the middle of `go build`, with no compiler error.

**Cause.** The container ran out of memory. Compiling large Go packages needs more than 1.5 GiB. The wizard gives the
container 75 % of the host's memory (at most 4 GiB), so a 2 GiB host leaves about 1.5 GiB.

**Check.** Inside the container:

```sh
cat /sys/fs/cgroup/memory.events     # oom_kill greater than 0 means the kernel killed a process
tail -n 50 <project>/.vibechat/build.log
```

**Fix.** Give the container **3 GiB or more**. On the host (applies at once, no restart):

```sh
incus config set vibechat-owner limits.memory 3GiB
```

If the host itself has too little memory, move to a larger machine. Only one Go build runs at a time on a server, so
several projects do not multiply the need.

## The agent answers 503

The message says which case it is:

| Message | Meaning | Fix |
| --- | --- | --- |
| "The agent is off on this machine: …" | the adapter's preflight failed: for Cursor the bridge or its sandbox helper is missing or broken; for Pi no bubblewrap, no Node 22.19+, no pinned Pi or no models | run `vibechat-server doctor`; reinstall the package for a broken bridge; see [contours](../concepts/contours.md) |
| "The agent runtime is not part of this build" | the chat's runtime has no adapter on this server (the edition does not list it) | Settings → Agents, or `edition apply` with the right `runtimes` |
| a missing credential | no Cursor key, or no key for the chosen provider | set it in Settings → Models and keys or with `set-key`; for Pi, set `VIBECHAT_<NAME>_KEY` and restart |

`vibechat-server --check-key` tells whether the stored Cursor key works and whether it is the right type of key.

## `host_key_changed` when connecting

The desktop app pins the server's SSH host key on the first connection. A different key afterwards is refused. If you
reinstalled or rebuilt the server, this is expected: in Settings choose **Forget server**, then connect again (the
app pins the new key). If you did not change the server, do not connect: someone may be in the middle.

## Preview does not open on macOS (`*.localhost`)

macOS's system resolver answers "no such host" for `<id>.preview.localhost`. The app works around it: on macOS each
preview gets its own `http://127.0.0.1:<port>` from the app. To force this on or off on any platform, start the app
with `VIBECHAT_PREVIEW_PORTS=1` or `0`. `vibechat --probe-localhost` checks whether the platform's webview resolves and
frames such names.

## Other

- **"Live preview of a Go project needs Go on the server"**: run `sudo vibechat-server ensure-go`.
- **"Live preview needs Bun"**: install Bun on the server (the wizard does) and restart.
- **"git is required to create projects"**: install git and restart.
- **A web login says "too many attempts"**: the page says "Too many attempts: wait a minute."; the limit is 5 a minute for the whole server.
- **Signed out after an update**: web sessions are kept in memory, so every restart signs you out.
- **An import is refused**: the message names the rule; see
  [first project](../getting-started/first-project.md#import-a-zip).
- **A provider host is unreachable from the Pi contour**: add the hosts that `vibechat-server egress-domains` prints
  to the container's egress allowlist.
