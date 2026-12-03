//! Parser and sysfs tests (docs/TESTING.md P, S). The conformance suite
//! covers most P and S cases end to end; these pin the functions directly.

use netprof::netio::{
    InterfaceStat, Name, ProcProvider, Source, Transport, detect_transport, link_speed_mbps,
    parse_proc_net_dev, parse_speed,
};
use std::path::Path;

const HEADER: &str = "Inter-|   Receive                                                |  Transmit\n face |bytes    packets errs drop fifo frame compressed multicast|bytes    packets errs drop fifo colls carrier compressed\n";

fn parse(body: &str, include: &[&str]) -> (Vec<InterfaceStat>, usize) {
    let inc: Vec<Vec<u8>> = include.iter().map(|s| s.as_bytes().to_vec()).collect();
    let mut out = Vec::new();
    let bad = parse_proc_net_dev(format!("{HEADER}{body}").as_bytes(), &inc, &mut out);
    (out, bad)
}

fn names(v: &[InterfaceStat]) -> Vec<String> {
    v.iter()
        .map(|s| String::from_utf8_lossy(s.name.as_bytes()).into_owned())
        .collect()
}

#[test]
fn p01_counters_exact_and_loopback_dropped() {
    let (v, bad) = parse(
        "    lo: 100 1 0 0 0 0 0 0 100 1 0 0 0 0 0 0\n  eth0: 5 6 0 0 0 0 0 0 7 8 0 0 0 0 0 0\n",
        &[],
    );
    assert_eq!(bad, 0);
    assert_eq!(names(&v), ["eth0"]);
    assert_eq!(
        (
            v[0].rx_bytes,
            v[0].rx_packets,
            v[0].tx_bytes,
            v[0].tx_packets
        ),
        (5, 6, 7, 8)
    );
}

#[test]
fn p02_counter_touching_colon() {
    let (v, bad) = parse("eth0:123 6 0 0 0 0 0 0 7 8 0 0 0 0 0 0\n", &[]);
    assert_eq!((bad, v[0].rx_bytes), (0, 123));
}

#[test]
fn p08_short_line_rejected_not_panicking() {
    let (v, bad) = parse(
        "eth0: 1 2 3 4 5 6 7 8 9 10 11 12\neth1: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
        &[],
    );
    assert_eq!((names(&v), bad), (vec!["eth1".to_string()], 1));
}

#[test]
fn p09_numbers() {
    for bad_field in [
        "-5",
        "+5",
        "0x10",
        "1_000",
        "1e3",
        "18446744073709551616",
        "99999999999999999999",
        "184467440737095516150",
        "1:",
    ] {
        let (v, bad) = parse(
            &format!("eth0: {bad_field} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n"),
            &[],
        );
        assert!(v.is_empty() && bad == 1, "{bad_field}");
    }
    let (v, _) = parse(
        "eth0: 18446744073709551615 0000123 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
        &[],
    );
    assert_eq!((v[0].rx_bytes, v[0].rx_packets), (u64::MAX, 123));
    // Long runs of leading zeros take the checked path and still parse.
    let (v, _) = parse(
        "eth0: 0000000000000000000000042 00000000000000000001 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n",
        &[],
    );
    assert_eq!((v[0].rx_bytes, v[0].rx_packets), (42, 1));
}

#[test]
fn p10_p12_include_and_duplicates() {
    let row = |n: &str| format!("{n}: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n");
    let body = ["docker0", "eth0", "veth1a2b", "ib0", "eth0"]
        .map(row)
        .concat();
    let (v, bad) = parse(&body, &["eth", "ib"]);
    assert_eq!(names(&v), ["eth0", "ib0"]);
    assert_eq!(bad, 1, "second eth0 counted as malformed");
}

#[test]
fn p16_large_file_not_truncated() {
    let body: String = (0..2000)
        .map(|i| format!("v{i:05}: {i} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n"))
        .collect();
    let (v, bad) = parse(&body, &[]);
    assert_eq!((v.len(), bad), (2000, 0));
    assert_eq!(v[1999].rx_bytes, 1999);
}

#[test]
fn s04_dangling_infiniband_symlink_is_absent() {
    let d = tempdir("s04");
    let dev = d.join("class/net/foo0/device");
    std::fs::create_dir_all(&dev).unwrap();
    std::os::unix::fs::symlink("/nonexistent/target", dev.join("infiniband")).unwrap();
    assert_eq!(
        detect_transport(&d, &Name::new(b"foo0").unwrap()),
        Transport::Unknown
    );
    std::fs::create_dir(d.join("class/net/foo0/device/real")).unwrap();
    std::fs::remove_file(dev.join("infiniband")).unwrap();
    std::os::unix::fs::symlink(dev.join("real"), dev.join("infiniband")).unwrap();
    assert_eq!(
        detect_transport(&d, &Name::new(b"foo0").unwrap()),
        Transport::Infiniband
    );
}

#[test]
fn s06_speed_parsing() {
    for (raw, want) in [
        (&b"25000\n"[..], Some(25000)),
        (b" \n100 \n", Some(100)),
        (b"+10", Some(10)),
        (b"-1\n", None),
        (b"0", None),
        (b"", None),
        (b"10G", None),
        (b"9223372036854775807", Some(i64::MAX)),
        (b"9223372036854775808", None),
    ] {
        assert_eq!(parse_speed(raw), want, "{:?}", String::from_utf8_lossy(raw));
    }
}

#[test]
fn s10_einval_on_real_loopback_speed() {
    // Reading /sys/class/net/lo/speed fails with EINVAL on Linux.
    let lo = Name::new(b"lo").unwrap();
    if Path::new("/sys/class/net/lo/speed").exists() {
        assert_eq!(link_speed_mbps(Path::new("/sys"), &lo), None);
    }
}

#[test]
fn p14_missing_file_is_a_read_error() {
    let d = tempdir("p14");
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut out = Vec::new();
    assert!(p.stats(&[], &mut out).is_err());
}

fn tempdir(tag: &str) -> std::path::PathBuf {
    let d = std::env::temp_dir().join(format!("netprof-test-{tag}-{}", std::process::id()));
    let _ = std::fs::remove_dir_all(&d);
    std::fs::create_dir_all(&d).unwrap();
    d
}

// O2 read path: kept-open file, pread, growing buffer, reused Parser.

fn many_lines(n: usize, rx: usize) -> String {
    let mut s = String::from(HEADER);
    for i in 0..n {
        s += &format!("  veth{i:05}: {} 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n", rx + i);
    }
    s
}

fn write_proc(root: &Path, body: &str) {
    std::fs::create_dir_all(root.join("net")).unwrap();
    std::fs::write(root.join("net").join("dev"), body).unwrap();
}

#[test]
fn p16_buffer_grows() {
    let d = tempdir("p16");
    let body = many_lines(1000, 7);
    write_proc(&d.join("proc"), &body);
    let mut p = ProcProvider::with_buffer(d.join("proc"), d.join("sys"), 16);
    let mut got = Vec::new();
    p.stats(&[], &mut got).unwrap();
    let mut want = Vec::new();
    assert_eq!(parse_proc_net_dev(body.as_bytes(), &[], &mut want), 0);
    assert_eq!(got.len(), 1000);
    assert_eq!(got, want);
}

#[test]
fn p17_rereads_changed_file() {
    let d = tempdir("p17");
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut out = Vec::new();
    for n in [3usize, 200, 1, 50] {
        write_proc(&d.join("proc"), &many_lines(n, n));
        p.stats(&[], &mut out).unwrap();
        assert_eq!(out.len(), n);
        assert_eq!(out[0].rx_bytes, n as u64);
    }
}

#[test]
fn p18_missing_then_back() {
    let d = tempdir("p18");
    let mut p = ProcProvider::new(d.join("proc"), d.join("sys"));
    let mut out = Vec::new();
    assert!(p.stats(&[], &mut out).is_err());
    write_proc(&d.join("proc"), &many_lines(2, 1));
    p.stats(&[], &mut out).unwrap();
    assert_eq!(out.len(), 2);
    write_proc(&d.join("proc2"), &many_lines(5, 1));
    p.set_roots(d.join("proc2"), d.join("sys"));
    p.stats(&[], &mut out).unwrap();
    assert_eq!(out.len(), 5);
}

#[test]
fn p19_parser_reuse_and_duplicates_past_the_scan_limit() {
    let mut parser = netprof::netio::Parser::default();
    let mut out = Vec::new();
    // 40 names (past the linear-scan limit), with a duplicate early and late.
    let mut body = many_lines(40, 0);
    body += "  veth00003: 9 9 0 0 0 0 0 0 9 9 0 0 0 0 0 0\n";
    body += "  veth00039: 9 9 0 0 0 0 0 0 9 9 0 0 0 0 0 0\n";
    for _ in 0..3 {
        assert_eq!(parser.parse(body.as_bytes(), &[], &mut out), 2);
        assert_eq!(out.len(), 40);
        assert_eq!(out[3].rx_bytes, 3);
        assert_eq!(out[39].rx_bytes, 39);
    }
    // A duplicate before the limit is caught by the scan.
    let small = format!(
        "{HEADER}  eth0: 1 2 0 0 0 0 0 0 3 4 0 0 0 0 0 0\n  eth0: 9 9 0 0 0 0 0 0 9 9 0 0 0 0 0 0\n"
    );
    assert_eq!(parser.parse(small.as_bytes(), &[], &mut out), 1);
    assert_eq!(out.len(), 1);
    assert_eq!(out[0].rx_bytes, 1);
}

fn set_ib(sys: &Path, name: &str, on: bool) {
    let d = sys.join("class/net").join(name).join("device/infiniband");
    if on {
        std::fs::create_dir_all(d).unwrap();
    } else {
        let _ = std::fs::remove_dir_all(d);
    }
}

fn transport_of(p: &mut ProcProvider, name: &str) -> Option<Transport> {
    let mut out = Vec::new();
    p.stats(&[], &mut out).unwrap();
    out.iter()
        .find(|s| s.name.as_bytes() == name.as_bytes())
        .map(|s| s.transport)
}

#[test]
fn s11_transport_cached_while_present_detected_again_on_return() {
    let d = tempdir("s11");
    let (proc, sys) = (d.join("proc"), d.join("sys"));
    let both = format!(
        "{HEADER}  eth0: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n  eth2: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n"
    );
    let one = format!("{HEADER}  eth0: 1 1 0 0 0 0 0 0 1 1 0 0 0 0 0 0\n");
    let mut p = ProcProvider::new(&proc, &sys);
    write_proc(&proc, &both);
    set_ib(&sys, "eth2", true);
    assert_eq!(transport_of(&mut p, "eth2"), Some(Transport::Infiniband));
    set_ib(&sys, "eth2", false);
    assert_eq!(
        transport_of(&mut p, "eth2"),
        Some(Transport::Infiniband),
        "cached while present"
    );
    // A failed read is not a disappearance.
    p.set_roots(d.join("nowhere"), sys.clone());
    assert!(p.stats(&[], &mut Vec::new()).is_err());
    p.set_roots(proc.clone(), sys.clone());
    assert_eq!(transport_of(&mut p, "eth2"), Some(Transport::Infiniband));
    write_proc(&proc, &one);
    assert_eq!(transport_of(&mut p, "eth2"), None);
    write_proc(&proc, &both);
    assert_eq!(
        transport_of(&mut p, "eth2"),
        Some(Transport::Ethernet),
        "detected again on return"
    );
}
