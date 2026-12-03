//! /proc/net/dev parsing and /sys metadata (docs/CONTRACT.md §1, §2).
//! Ports internal/netio/procnetdev.go, sysfs.go and procprovider.go.

use std::collections::{HashMap, HashSet};
use std::fmt;
use std::fs::File;
use std::hash::{BuildHasherDefault, Hasher};
use std::io;
use std::os::unix::fs::FileExt;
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
///
/// One pass over the fields: each must be a decimal u64 (the first 16 are
/// checked, the rest ignored). Up to 19 digits cannot overflow, so only
/// longer fields pay for checked arithmetic.
pub fn parse_line(line: &[u8]) -> Option<(Name, [u64; 4])> {
    let colon = line.iter().rposition(|&c| c == b':')?;
    let name = Name::new(trim_space(&line[..colon]))?;
    let mut vals = [0u64; FIELDS];
    let mut i = colon + 1;
    for val in vals.iter_mut() {
        while i < line.len() && is_space(line[i]) {
            i += 1;
        }
        if i == line.len() {
            return None;
        }
        let start = i;
        let mut v: u64 = 0;
        while i < line.len() && !is_space(line[i]) {
            let d = line[i].wrapping_sub(b'0');
            if d > 9 {
                return None;
            }
            v = if i - start < 19 {
                v * 10 + u64::from(d)
            } else {
                v.checked_mul(10)?.checked_add(u64::from(d))?
            };
            i += 1;
        }
        *val = v;
    }
    Some((name, [vals[0], vals[1], vals[8], vals[9]]))
}

fn has_prefix(name: &Name, include: &[Vec<u8>]) -> bool {
    include.iter().any(|p| name.starts_with(p))
}

/// Parses /proc/net/dev per the contract into `out` (cleared first), with
/// transport left Unknown. Returns how many data lines were rejected.
/// A one-shot wrapper around [`Parser`].
pub fn parse_proc_net_dev(data: &[u8], include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> usize {
    Parser::default().parse(data, include, out)
}

/// Below this many kept interfaces a duplicate check scans them; above it,
/// a set is faster.
const LINEAR_DUP_CHECK: usize = 16;

/// Parses /proc/net/dev repeatedly without allocating once its set has grown
/// to the number of interfaces (O2). Duplicate names are found in O(1) with
/// a set instead of scanning every interface kept so far.
#[derive(Default)]
pub struct Parser {
    seen: HashSet<Name, BuildHasherDefault<NameHasher>>,
}

impl Parser {
    /// Parses into `out` (cleared first); the rules are [`parse_proc_net_dev`]'s.
    pub fn parse(
        &mut self,
        data: &[u8],
        include: &[Vec<u8>],
        out: &mut Vec<InterfaceStat>,
    ) -> usize {
        out.clear();
        self.seen.clear();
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
            // Scan while few are kept; past that, switch to the set.
            let dup = if self.seen.is_empty() && out.len() < LINEAR_DUP_CHECK {
                out.iter().any(|s| s.name == name)
            } else {
                if self.seen.is_empty() {
                    self.seen.extend(out.iter().map(|s| s.name));
                }
                !self.seen.insert(name)
            };
            if dup {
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
}

/// FNV-1a over a name's bytes: names are short and not attacker-chosen in a
/// way that matters here, so a simple hash beats SipHash.
pub struct NameHasher(u64);

impl Default for NameHasher {
    fn default() -> Self {
        NameHasher(0xcbf2_9ce4_8422_2325)
    }
}

impl Hasher for NameHasher {
    fn finish(&self) -> u64 {
        self.0
    }
    fn write(&mut self, bytes: &[u8]) {
        for &b in bytes {
            self.0 ^= u64::from(b);
            self.0 = self.0.wrapping_mul(0x0100_0000_01b3);
        }
    }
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

/// How many times the link's line rate a byte counter may appear to grow
/// before the step counts as a glitch (O9). Same as netio.GlitchSlack in Go.
pub const GLITCH_SLACK: u64 = 2;

/// One counter step faster than the link (O9): `delta` bytes in
/// `elapsed_ns`, measured from the sample at which the counter last changed,
/// on a link negotiated at `link_mbps`. Ports internal/netio/glitch.go.
#[derive(Clone, Copy, Debug, PartialEq, Eq, Default)]
pub struct Glitch {
    pub name: Name,
    /// 0 rx, 1 tx.
    pub dir: u8,
    pub delta: u64,
    pub elapsed_ns: i64,
    pub link_mbps: i64,
}

impl Glitch {
    pub fn dir_name(&self) -> &'static str {
        if self.dir == 0 { "rx" } else { "tx" }
    }
}

/// Whether `delta` bytes in `elapsed_ns` is more than GLITCH_SLACK times what
/// a `mbps` link carries: delta × 4000 > mbps × elapsed_ns, exactly, in 128
/// bits.
pub fn over_link(delta: u64, mbps: i64, elapsed_ns: i64) -> bool {
    if mbps <= 0 || elapsed_ns <= 0 {
        return false;
    }
    (delta as u128) * (8_000_000_000 / (GLITCH_SLACK as u128 * 1_000_000))
        > (mbps as u128) * (elapsed_ns as u128)
}

/// A source of NIC counters for the sampler.
pub trait Source {
    /// Reads every included interface into `out` (cleared first).
    fn stats(&mut self, include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()>;
    /// `stats` for a sample taken at monotonic time `t`. A source that knows
    /// link speeds also checks each byte counter against them (O9); take the
    /// glitches found with `take_glitches`.
    fn stats_at(
        &mut self,
        _t: i64,
        include: &[Vec<u8>],
        out: &mut Vec<InterfaceStat>,
    ) -> io::Result<()> {
        self.stats(include, out)
    }
    /// Appends the glitches found since the last call to `dst`.
    fn take_glitches(&mut self, _dst: &mut Vec<Glitch>) {}
    /// Lines rejected as malformed so far.
    fn malformed(&self) -> u64 {
        0
    }
}

/// The read buffer's first size; it doubles until the file fits (P16).
pub const PROC_BUF_INITIAL: usize = 4096;

/// Reads <proc_root>/net/dev and detects transport under <sys_root>.
///
/// O3: each interface's transport is cached while it stays present.
///
/// O9: with `stats_at`, each byte counter is also checked against the link
/// speed read when its interface was found.
///
/// O2: the file is opened once and re-read with pread from offset 0 into a
/// buffer kept between reads, which grows when the file outgrows it; the
/// parse reuses a [`Parser`] and the caller's Vec, so a read allocates
/// nothing once warmed up.
pub struct ProcProvider {
    proc_root: PathBuf,
    sys_root: PathBuf,
    path: PathBuf,
    file: Option<File>,
    buf: Vec<u8>,
    buf_initial: usize,
    parser: Parser,
    malformed: u64,
    transports: HashMap<Name, Cached, BuildHasherDefault<NameHasher>>,
    reads: u64,
    glitches: Vec<Glitch>,
}

/// A cached transport (O3) and the read that last saw its interface, with
/// the glitch check's state (O9) boxed so the map's entries stay small for
/// the transport pass.
struct Cached {
    transport: Transport,
    seen: u64,
    g: Box<GlitchState>,
}

/// The link speed read when the transport was (0 if unknown) and, per
/// direction, the last value and when it was first seen.
#[derive(Default)]
struct GlitchState {
    mbps: i64,
    valid: bool,
    last: [u64; 2],
    chg: [i64; 2],
}

impl ProcProvider {
    pub fn new(proc_root: impl Into<PathBuf>, sys_root: impl Into<PathBuf>) -> Self {
        Self::with_buffer(proc_root, sys_root, PROC_BUF_INITIAL)
    }
    /// A provider whose read buffer starts at `initial` bytes (tests use a
    /// small one to exercise growth).
    pub fn with_buffer(
        proc_root: impl Into<PathBuf>,
        sys_root: impl Into<PathBuf>,
        initial: usize,
    ) -> Self {
        let proc_root = proc_root.into();
        ProcProvider {
            path: proc_root.join("net").join("dev"),
            proc_root,
            sys_root: sys_root.into(),
            file: None,
            buf: Vec::new(),
            buf_initial: initial.max(1),
            parser: Parser::default(),
            malformed: 0,
            transports: HashMap::default(),
            reads: 0,
            glitches: Vec::new(),
        }
    }
    /// Points the provider at another tree. The file is reopened on the
    /// next read even if the roots are unchanged, so a replaced file is
    /// never read through a stale descriptor. Cached transports are kept:
    /// replay steps are snapshots of one host.
    pub fn set_roots(&mut self, proc_root: PathBuf, sys_root: PathBuf) {
        self.path = proc_root.join("net").join("dev");
        self.proc_root = proc_root;
        self.sys_root = sys_root;
        self.file = None;
    }
    pub fn sys_root(&self) -> &Path {
        &self.sys_root
    }
    pub fn proc_root(&self) -> &Path {
        &self.proc_root
    }

    /// Reads the whole file through the kept-open descriptor. A failed read
    /// drops the descriptor, so the next read opens the file again (P14).
    pub fn read(&mut self) -> io::Result<&[u8]> {
        let n = self.fill()?;
        Ok(&self.buf[..n])
    }

    /// Sets each interface's transport from the cache (O3), for the
    /// interfaces of one successful read. It is detected when an interface
    /// is first seen and again when it comes back after missing from a read,
    /// since the name may then belong to another device (S11); while it
    /// stays present it is not read again.
    pub fn apply_transport(&mut self, stats: &mut [InterfaceStat]) {
        self.apply::<false>(stats, 0);
    }

    /// apply_transport, and with CHECK the glitch check (O9) for a sample
    /// taken at `t`. The link speed is read when the transport is detected,
    /// and the check starts over then; the first checked read after that
    /// only records the counters. CHECK is a constant so the transport-only
    /// pass compiles to the loop it was before O9.
    fn apply<const CHECK: bool>(&mut self, stats: &mut [InterfaceStat], t: i64) {
        self.reads += 1;
        let now = self.reads;
        for s in stats.iter_mut() {
            let sys = &self.sys_root;
            let c = self.transports.entry(s.name).or_insert_with(|| Cached {
                transport: Transport::Unknown,
                seen: 0,
                g: Box::default(),
            });
            if c.seen == 0 || c.seen != now - 1 {
                c.transport = detect_transport(sys, &s.name);
                c.g.mbps = link_speed_mbps(sys, &s.name).unwrap_or(0);
                c.g.valid = false;
            }
            c.seen = now;
            s.transport = c.transport;
            if !CHECK {
                continue;
            }
            let c = &mut *c.g;
            let vals = [s.rx_bytes, s.tx_bytes];
            if !c.valid {
                c.valid = true;
                c.last = vals;
                c.chg = [t; 2];
                continue;
            }
            for (d, &v) in vals.iter().enumerate() {
                if v == c.last[d] {
                    continue;
                }
                // A drop is a reset or a wrap, not a glitch.
                if v > c.last[d] && over_link(v - c.last[d], c.mbps, t - c.chg[d]) {
                    self.glitches.push(Glitch {
                        name: s.name,
                        dir: d as u8,
                        delta: v - c.last[d],
                        elapsed_ns: t - c.chg[d],
                        link_mbps: c.mbps,
                    });
                }
                c.last[d] = v;
                c.chg[d] = t;
            }
        }
        // Forget interfaces that are gone once they outnumber live ones.
        if self.transports.len() > 2 * stats.len() + 64 {
            self.transports.retain(|_, c| c.seen == now);
        }
    }

    fn fill(&mut self) -> io::Result<usize> {
        if self.file.is_none() {
            self.file = Some(File::open(&self.path)?);
        }
        if self.buf.is_empty() {
            self.buf.resize(self.buf_initial, 0);
        }
        let mut off = 0;
        loop {
            let f = self.file.as_ref().expect("opened above");
            match f.read_at(&mut self.buf[off..], off as u64) {
                Ok(0) => return Ok(off),
                Ok(n) => {
                    off += n;
                    if off == self.buf.len() {
                        // Full: the file may be longer (P16).
                        let len = self.buf.len();
                        self.buf.resize(2 * len, 0);
                    }
                }
                Err(e) if e.kind() == io::ErrorKind::Interrupted => {}
                Err(e) => {
                    self.file = None;
                    return Err(e);
                }
            }
        }
    }
}

impl Source for ProcProvider {
    fn stats(&mut self, include: &[Vec<u8>], out: &mut Vec<InterfaceStat>) -> io::Result<()> {
        let n = match self.fill() {
            Ok(n) => n,
            Err(e) => {
                out.clear();
                return Err(e);
            }
        };
        self.malformed += self.parser.parse(&self.buf[..n], include, out) as u64;
        self.apply::<false>(out, 0);
        Ok(())
    }
    fn stats_at(
        &mut self,
        t: i64,
        include: &[Vec<u8>],
        out: &mut Vec<InterfaceStat>,
    ) -> io::Result<()> {
        let n = match self.fill() {
            Ok(n) => n,
            Err(e) => {
                out.clear();
                return Err(e);
            }
        };
        self.malformed += self.parser.parse(&self.buf[..n], include, out) as u64;
        self.apply::<true>(out, t);
        Ok(())
    }
    fn take_glitches(&mut self, dst: &mut Vec<Glitch>) {
        dst.append(&mut self.glitches);
    }
    fn malformed(&self) -> u64 {
        self.malformed
    }
}
