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
    for bad_field in ["-5", "+5", "0x10", "1_000", "1e3", "18446744073709551616"] {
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
