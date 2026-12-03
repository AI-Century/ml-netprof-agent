//! The binary end to end: J08 (SIGTERM), G01 (GPU listed as missing), K
//! (config errors exit non-zero).

use std::process::{Command, Stdio};
use std::time::Duration;

const BIN: &str = env!("CARGO_BIN_EXE_netprof");

fn fixture_root() -> std::path::PathBuf {
    let d = std::env::temp_dir().join(format!("netprof-cli-{}", std::process::id()));
    std::fs::create_dir_all(d.join("proc/net")).unwrap();
    std::fs::create_dir_all(d.join("sys/class/net/eth0")).unwrap();
    std::fs::write(
        d.join("proc/net/dev"),
        "Inter-|   Receive\n face |bytes\n  eth0: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
    )
    .unwrap();
    std::fs::write(d.join("sys/class/net/eth0/speed"), "1000\n").unwrap();
    std::fs::write(d.join("empty.yaml"), "").unwrap();
    d
}

#[test]
fn j08_g01_sigterm_drains_and_writes_end_line() {
    let d = fixture_root();
    let out = d.join("j08.jsonl");
    let mut child = Command::new(BIN)
        .args([
            "-config",
            d.join("empty.yaml").to_str().unwrap(),
            "-listen",
            "off",
            "-rate-hz",
            "100",
        ])
        .args([
            "-proc-root",
            d.join("proc").to_str().unwrap(),
            "-sys-root",
            d.join("sys").to_str().unwrap(),
        ])
        .args(["-jsonl", out.to_str().unwrap(), "-jsonl-flush-ms", "1000"])
        .stderr(Stdio::null())
        .spawn()
        .unwrap();
    std::thread::sleep(Duration::from_millis(400));
    rustix::process::kill_process(
        rustix::process::Pid::from_child(&child),
        rustix::process::Signal::TERM,
    )
    .unwrap();
    let status = child.wait().unwrap();
    assert!(status.success(), "{status:?}");
    let text = std::fs::read_to_string(&out).unwrap();
    let lines: Vec<&str> = text.lines().collect();
    let start = lines[0];
    assert!(start.contains("\"event\":\"start\""));
    assert!(start.contains("\"missing\":{\"gpu\":"), "G01: {start}");
    assert!(start.contains("\"link_mbps\":{\"eth0\":1000}"));
    let end = lines.last().unwrap();
    assert!(end.contains("\"event\":\"end\""), "{end}");
    // Every sample was drained before the end line (flush was 1 s, run 0.4 s).
    let rows = lines
        .iter()
        .filter(|l| l.contains("\"src\":\"net\""))
        .count();
    assert!(rows > 0);
    assert!(
        end.contains(&format!("\"samples\":{rows},")),
        "{rows} rows, {end}"
    );
}

#[test]
fn k_config_errors_exit_nonzero() {
    let d = fixture_root();
    let bad = d.join("bad.yaml");
    std::fs::write(&bad, "sampler:\n  rate_hz: 0\n").unwrap();
    let run = |cfg: &std::path::Path, extra: &[&str]| {
        Command::new(BIN)
            .args(["-config", cfg.to_str().unwrap(), "-check-config"])
            .args(extra)
            .output()
            .unwrap()
    };
    assert!(!run(&bad, &[]).status.success());
    assert!(run(&bad, &["-rate-hz", "50"]).status.success());
    assert!(!run(&d.join("missing.yaml"), &[]).status.success());
    let ok = run(&d.join("empty.yaml"), &["--rate-hz=10"]);
    assert_eq!(String::from_utf8_lossy(&ok.stdout), "config ok\n");
}
