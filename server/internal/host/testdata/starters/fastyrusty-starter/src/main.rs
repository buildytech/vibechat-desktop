//! `site` — one binary: web server, admin panel, migrations and console commands.
//!
//! Extra flags understood before the Laravel command line (they become environment variables):
//! `--preset <crm|kanban|blog|corporate|shop>`, `--port <n>`, `--host <ip>`, `--data-dir <path>`.
//! `site dev --port 4000` serves on 127.0.0.1:4000 for previews; `/healthz` answers when ready.
//! With no command (double-clicking the binary), the site migrates, seeds once, and serves.

use std::process::ExitCode;

#[global_allocator]
static GLOBAL: mimalloc::MiMalloc = mimalloc::MiMalloc;

fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().collect();
    let rest = match app::boot::prepare(&args) {
        Ok(rest) => rest,
        Err(message) => {
            eprintln!("{message}");
            return ExitCode::FAILURE;
        }
    };
    if let Some(code) = app::boot::reexec_if_needed(&args, &rest) {
        return code;
    }
    app::configure().run()
}
