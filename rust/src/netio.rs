//! /proc/net/dev parsing and /sys metadata (docs/CONTRACT.md §1, §2).
//! Ports internal/netio/procnetdev.go, sysfs.go and procprovider.go.

use std::fmt;
use std::io;
use std::path::{Path, PathBuf};

/// Longest interface name the kernel allows (IFNAMSIZ 16 with the NUL).
pub const MAX_IFACE_NAME: usize = 15;
const FIELDS: usize = 16;

/// An interface name held inline, so samples are `Copy` and the ring never
/// allocates for them.
#[derive(Clone, Copy, PartialEq, Eq, Hash, Default)]
pub struct Name {
    len: u8,
    buf: [u8; MAX_IFACE_NAME],
}

impl Name {
    /// Returns None for an empty name or one longer than 15 bytes.
    pub fn new(b: &[u8]) -> Option<Name> {
        if b.is_empty() || b.len() > MAX_IFACE_NAME {
            return None;
        }
        let mut n = Name {
            len: b.len() as u8,
            buf: [0; MAX_IFACE_NAME],
        };
        n.buf[..b.len()].copy_from_slice(b);
        Some(n)
    }
    pub fn as_bytes(&self) -> &[u8] {
        &self.buf[..self.len as usize]
    }
    pub fn starts_with(&self, p: &[u8]) -> bool {
        self.as_bytes().starts_with(p)
    }
    /// The name as a path component (interface names never hold '/').
    pub fn to_os(&self) -> std::ffi::OsString {
        use std::os::unix::ffi::OsStrExt;
        std::ffi::OsStr::from_bytes(self.as_bytes()).to_os_string()
    }
}

impl fmt::Debug for Name {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        write!(f, "{:?}", String::from_utf8_lossy(self.as_bytes()))
    }
}

#[derive(Clone, Copy, Debug, PartialEq, Eq, Default)]
pub enum Transport {
    Ethernet,
    Infiniband,
    Efa,
    #[default]
    Unknown,
}

impl Transport {
    pub fn as_str(self) -> &'static str {
        match self {
            Transport::Ethernet => "ethernet",
            Transport::Infiniband => "infiniband",
            Transport::Efa => "efa",
            Transport::Unknown => "unknown",
        }
    }
}

/// One interface's counters in one sample.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Default)]
pub struct InterfaceStat {
    pub name: Name,
    pub transport: Transport,
    pub rx_bytes: u64,
    pub tx_bytes: u64,
    pub rx_packets: u64,
    pub tx_packets: u64,
}

/// Contract whitespace: space, \t, \r, \v, \f (not \n).
#[inline]
pub fn is_space(b: u8) -> bool {
    matches!(b, b' ' | b'\t' | b'\r' | 0x0b | 0x0c)
}

/// Plain decimal u64: digits only, no sign, no overflow.
#[inline]
pub fn parse_u64(b: &[u8]) -> Option<u64> {
    if b.is_empty() {
        return None;
    }
    let mut v: u64 = 0;
    for &c in b {
        if !c.is_ascii_digit() {
            return None;
        }
        v = v.checked_mul(10)?.checked_add(u64::from(c - b'0'))?;
    }
    Some(v)
}

fn trim_space(mut b: &[u8]) -> &[u8] {
    while let [first, rest @ ..] = b {
        if !is_space(*first) {
            break;
        }
        b = rest;
    }
    while let [rest @ .., last] = b {
        if !is_space(*last) {
            break;
        }
        b = rest;
    }
    b
}

/// Parses one data line (without its '\n') into the name and the four
/// counters we keep: rx bytes, rx packets, tx bytes, tx packets.
pub fn parse_line(line: &[u8]) -> Option<(Name, [u64; 4])> {
    let colon = line.iter().rposition(|&c| c == b':')?;
    let name = Name::new(trim_space(&line[..colon]))?;
    let mut vals = [0u64; FIELDS];
    let mut n = 0;
    for field in line[colon + 1..]
        .split(|&c| is_space(c))
        .filter(|f| !f.is_empty())
    {
        if n == FIELDS {
            break;
        }
        vals[n] = parse_u64(field)?;
        n += 1;
    }
    if n < FIELDS {
        return None;
    }
    Some((name, [vals[0], vals[1], vals[8], vals[9]]))
}

fn has_prefix(name: &Name, include: &[Vec<u8>]) -> bool {
    include.iter().any(|p| name.starts_with(p))
}

/// Parses /proc/net/dev per the contract into `out` (cleared first), with
/// transport left Unknown. Returns how many data lines were rejected.
pub fn parse_proc_net_dev(data: &[u8], include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> usize {
    out.clear();
    let mut malformed = 0;
    let mut rest = data;
    let mut line_no = 0;
    while !rest.is_empty() {
        line_no += 1;
        let Some(nl) = rest.iter().position(|&c| c == b'\n') else {
            if line_no > 2 && !trim_space(rest).is_empty() {
                malformed += 1; // unterminated last line: a truncated read
            }
            break;
        };
        let line = &rest[..nl];
        rest = &rest[nl + 1..];
        if line_no <= 2 || trim_space(line).is_empty() {
            continue;
        }
        let Some((name, [rxb, rxp, txb, txp])) = parse_line(line) else {
            malformed += 1;
            continue;
        };
        if name.as_bytes() == b"lo" || name.as_bytes() == b"lo0" {
            continue;
        }
        if !include.is_empty() && !has_prefix(&name, include) {
            continue;
        }
        if out.iter().any(|s| s.name == name) {
            malformed += 1;
            continue;
        }
        out.push(InterfaceStat {
            name,
            transport: Transport::Unknown,
            rx_bytes: rxb,
            rx_packets: rxp,
            tx_bytes: txb,
            tx_packets: txp,
        });
    }
    malformed
}

fn class_net(sys_root: &Path, name: &Name) -> PathBuf {
    sys_root.join("class").join("net").join(name.to_os())
}

/// Transport from sysfs, then from the name prefix.
pub fn detect_transport(sys_root: &Path, name: &Name) -> Transport {
    if class_net(sys_root, name)
        .join("device")
        .join("infiniband")
        .metadata()
        .is_ok()
    {
        return Transport::Infiniband;
    }
    if name.starts_with(b"ib") {
        Transport::Infiniband
    } else if name.starts_with(b"efa") {
        Transport::Efa
    } else if name.starts_with(b"eth") || name.starts_with(b"en") {
        Transport::Ethernet
    } else {
        Transport::Unknown
    }
}

/// Negotiated link speed in Mbit/s; None unless the file reads as an
/// integer > 0.
pub fn link_speed_mbps(sys_root: &Path, name: &Name) -> Option<i64> {
    let raw = std::fs::read(class_net(sys_root, name).join("speed")).ok()?;
    parse_speed(&raw)
}

pub fn parse_speed(raw: &[u8]) -> Option<i64> {
    let ws = |c: &u8| is_space(*c) || *c == b'\n';
    let start = raw.iter().position(|c| !ws(c)).unwrap_or(raw.len());
    let end = raw.iter().rposition(|c| !ws(c)).map_or(start, |e| e + 1);
    let mut b = &raw[start..end];
    let mut neg = false;
    if let [s @ (b'-' | b'+'), rest @ ..] = b {
        neg = *s == b'-';
        b = rest;
    }
    let v = parse_u64(b)?;
    if neg || v == 0 || v > i64::MAX as u64 {
        return None;
    }
    Some(v as i64)
}

/// A source of NIC counters for the sampler.
pub trait Source {
    /// Reads every included interface into `out` (cleared first).
    fn stats(&mut self, include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()>;
    /// Lines rejected as malformed so far.
    fn malformed(&self) -> u64 {
        0
    }
}

/// Reads <proc_root>/net/dev and detects transport under <sys_root>.
pub struct ProcProvider {
    proc_root: PathBuf,
    sys_root: PathBuf,
    malformed: u64,
}

impl ProcProvider {
    pub fn new(proc_root: impl Into<PathBuf>, sys_root: impl Into<PathBuf>) -> Self {
        ProcProvider {
            proc_root: proc_root.into(),
            sys_root: sys_root.into(),
            malformed: 0,
        }
    }
    pub fn set_roots(&mut self, proc_root: PathBuf, sys_root: PathBuf) {
        self.proc_root = proc_root;
        self.sys_root = sys_root;
    }
    pub fn sys_root(&self) -> &Path {
        &self.sys_root
    }
}

impl Source for ProcProvider {
    fn stats(&mut self, include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()> {
        let data = std::fs::read(self.proc_root.join("net").join("dev"))?;
        let mut parsed = Vec::new();
        self.malformed += parse_proc_net_dev(&data, include, &mut parsed) as u64;
        for s in parsed.iter_mut() {
            s.transport = detect_transport(&self.sys_root, &s.name);
        }
        out.clear();
        out.extend_from_slice(&parsed);
        Ok(())
    }
    fn malformed(&self) -> u64 {
        self.malformed
    }
}
