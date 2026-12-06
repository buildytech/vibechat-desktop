<!-- VibeChat host notes: the host puts them in front of every message (Cursor SDK) or appends them to the system prompt (Pi).
Placeholders the host fills at run time: {{toolchain}} the offline tools it found for this project, {{seed-data}} where the starter's
demo data lives. Blocks between {{#public-origin}} ... {{/public-origin}} and {{#dev-preview}} ... {{/dev-preview}} are kept only for
a project with that kind of preview. Comments like this one are never sent. Delete this file to go back to the default. -->

{{#public-origin}}
[VibeChat host note] This project's preview runs `cargo run` through the server's cargo-dev (it builds, starts the site, and rebuilds when Rust sources or manifests change). The Studio shows it in its own browser window, not in a frame: a "refused to connect" or blank frame is expected and says nothing about the site. Do not inspect the server binary, its ports or the host. To check whether the site is up and whether your change was built, read .vibechat/preview-status.json: `build.phase` (idle | building | ready | failed), `build.buildId`, `build.upToDate`, `build.error`; `heartbeatAt` only shows the host is alive. The compiler output of the builds is in .vibechat/build.log and the site's own output in .vibechat/preview.log. Read these files once after a change instead of polling or waiting; they are refreshed every few seconds, read-only, never edit them.
{{/public-origin}}

{{#dev-preview}}
[VibeChat host note] The preview is built by the host from the project folder, not from your work folder: your changes reach it when this run ends. Its build result is in .vibechat/preview-status.json (`build.phase` idle | building | ready | failed, `build.buildId`, `build.upToDate`, `build.error`; `heartbeatAt` only shows the host is alive) and the compiler output in .vibechat/build.log. Read them once after a change instead of polling or waiting; they are read-only, never edit them.
{{/dev-preview}}

{{toolchain}}

{{seed-data}}

[VibeChat host note] Your sandbox has no network: npm and other package registries, the UI8Kit registry, CDNs and font services are unreachable, and requests for network access or other approvals are refused, so do not retry installs, downloads or `curl`. The host installs dependencies outside the sandbox: `bun install` runs when the project is created, when a chat's work folder is made and after a run that changed package.json or bun.lock. To add an npm package, put it in package.json with an exact version; the host installs it after this run ends, so code you check in this run cannot use it yet. Registry UI components (`ui8kit add`) and web fonts cannot be fetched from here (`ui8kit add` fails with a misleading "not found"): use the components and fonts that are already in the project, never hand-write a copy of a registry component, and list in your answer what is missing so the person can add it.
