//! JSON lines in compute-sweep's tracer v1 format (docs/CONTRACT.md §5).
//! Ports internal/jsonl/writer.go; the bytes must match exactly.

use crate::netio::{Name, Transport};
use crate::ring::{Ring, Sample};
use crate::sampler::{Counters, GlitchEvent};
use std::io::{self, BufWriter, Write};
use std::sync::Arc;

pub struct StartInfo<'a> {
    pub collector: &'a str,
    pub collector_version: &'a str,
    /// Interfaces present at start, with transport and link speed.
    pub ifaces: Vec<(Name, Transport, Option<i64>)>,
    pub missing: Vec<(&'a str, String)>,
    pub net_hz: f64,
    pub mono_origin: i64,
    pub wall_origin: i64,
}

pub struct EndInfo {
    pub mono_ns: i64,
    pub samples: u64,
    pub missed: u64,
    pub read_errors: u64,
    pub malformed: u64,
    pub degraded: u64,
}

/// <seconds>.<9 digits> from integer Unix ns.
pub fn push_t(b: &mut Vec<u8>, wall_ns: i64) {
    let mut ns = wall_ns;
    if ns < 0 {
        b.push(b'-');
        ns = -ns;
    }
    push_u64(b, (ns / 1_000_000_000) as u64);
    b.push(b'.');
    let frac = ns % 1_000_000_000;
    let mut div = 100_000_000;
    while div > 0 {
        b.push(b'0' + (frac / div % 10) as u8);
        div /= 10;
    }
}

pub fn push_u64(b: &mut Vec<u8>, mut v: u64) {
    let mut tmp = [0u8; 20];
    let mut i = tmp.len();
    loop {
        i -= 1;
        tmp[i] = b'0' + (v % 10) as u8;
        v /= 10;
        if v == 0 {
            break;
        }
    }
    b.extend_from_slice(&tmp[i..]);
}

pub fn push_i64(b: &mut Vec<u8>, v: i64) {
    if v < 0 {
        b.push(b'-');
    }
    push_u64(b, v.unsigned_abs());
}

/// Printable ASCII except '"' and BACKSLASH as is, those two escaped, every
/// other byte as BACKSLASH u00XX.
pub fn push_str(b: &mut Vec<u8>, s: &[u8]) {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    b.push(b'"');
    for &c in s {
        match c {
            b'"' | b'\\' => b.extend_from_slice(&[b'\\', c]),
            0x20..=0x7e => b.push(c),
            _ => b.extend_from_slice(&[
                b'\\',
                b'u',
                b'0',
                b'0',
                HEX[(c >> 4) as usize],
                HEX[(c & 15) as usize],
            ]),
        }
    }
    b.push(b'"');
}

/// Net rows for one sample, each ending in '\n'.
pub fn push_sample(b: &mut Vec<u8>, wall_ns: i64, s: &Sample) {
    for st in &s.stats {
        b.extend_from_slice(b"{\"t\":");
        push_t(b, wall_ns);
        b.extend_from_slice(b",\"mono_ns\":");
        push_i64(b, s.t);
        b.extend_from_slice(b",\"src\":\"net\",\"dev\":");
        push_str(b, st.name.as_bytes());
        b.extend_from_slice(b",\"rx_bytes\":");
        push_u64(b, st.rx_bytes);
        b.extend_from_slice(b",\"tx_bytes\":");
        push_u64(b, st.tx_bytes);
        b.extend_from_slice(b",\"rx_packets\":");
        push_u64(b, st.rx_packets);
        b.extend_from_slice(b",\"tx_packets\":");
        push_u64(b, st.tx_packets);
        b.extend_from_slice(b"}\n");
    }
}

/// One glitch line (O9), ending in '\n'.
pub fn push_glitch(b: &mut Vec<u8>, wall_ns: i64, e: &GlitchEvent) {
    b.extend_from_slice(b"{\"t\":");
    push_t(b, wall_ns);
    b.extend_from_slice(b",\"mono_ns\":");
    push_i64(b, e.t);
    b.extend_from_slice(b",\"src\":\"meta\",\"event\":\"glitch\",\"dev\":");
    push_str(b, e.g.name.as_bytes());
    b.extend_from_slice(b",\"dir\":\"");
    b.extend_from_slice(e.g.dir_name().as_bytes());
    b.extend_from_slice(b"\",\"delta\":");
    push_u64(b, e.g.delta);
    b.extend_from_slice(b",\"elapsed_ns\":");
    push_i64(b, e.g.elapsed_ns);
    b.extend_from_slice(b",\"link_mbps\":");
    push_i64(b, e.g.link_mbps);
    b.extend_from_slice(b"}\n");
}

pub struct Writer<W: Write> {
    w: BufWriter<W>,
    line: Vec<u8>,
    batch: Vec<Sample>,
    after: u64,
    lost: u64,
    mono_origin: i64,
    wall_origin: i64,
    /// Glitch lines (O9): where events come from, and those taken but not
    /// yet written.
    glitches: Option<Arc<Counters>>,
    pending: Vec<GlitchEvent>,
}

impl<W: Write> Writer<W> {
    pub fn new(w: W, batch: usize) -> Self {
        Writer {
            w: BufWriter::with_capacity(1 << 16, w),
            line: Vec::with_capacity(512),
            batch: vec![Sample::default(); batch.max(1)],
            after: 0,
            lost: 0,
            mono_origin: 0,
            wall_origin: 0,
            glitches: None,
            pending: Vec::new(),
        }
    }

    /// Makes the writer write a glitch line for each event the sampler
    /// queues in `c`, after the net rows of the sample it was found in.
    pub fn set_glitch_source(&mut self, c: Arc<Counters>) {
        self.glitches = Some(c);
    }

    fn take_glitches(&mut self) {
        if let Some(c) = &self.glitches {
            c.take_glitch_events(&mut self.pending);
        }
    }

    /// Writes the pending events with t < `t`, or t <= `t` when `through`.
    fn write_glitches(&mut self, t: i64, through: bool) -> io::Result<()> {
        let mut n = 0;
        while n < self.pending.len() && (self.pending[n].t < t || through && self.pending[n].t == t)
        {
            let e = self.pending[n];
            self.line.clear();
            let wall = self.wall(e.t);
            push_glitch(&mut self.line, wall, &e);
            self.w.write_all(&self.line)?;
            n += 1;
        }
        self.pending.drain(..n);
        Ok(())
    }

    fn wall(&self, mono: i64) -> i64 {
        self.wall_origin + (mono - self.mono_origin)
    }

    fn emit(&mut self) -> io::Result<()> {
        self.line.push(b'\n');
        self.w.write_all(&self.line)?;
        self.line.clear();
        Ok(())
    }

    pub fn start(&mut self, si: &StartInfo) -> io::Result<()> {
        self.mono_origin = si.mono_origin;
        self.wall_origin = si.wall_origin;
        let b = &mut self.line;
        b.clear();
        b.extend_from_slice(b"{\"t\":");
        push_t(b, si.wall_origin);
        b.extend_from_slice(
            b",\"src\":\"meta\",\"event\":\"start\",\"tracer_version\":1,\"collector\":",
        );
        push_str(b, si.collector.as_bytes());
        b.extend_from_slice(b",\"collector_version\":");
        push_str(b, si.collector_version.as_bytes());
        b.extend_from_slice(b",\"sources\":[\"net\"],\"missing\":{");
        for (i, (k, v)) in si.missing.iter().enumerate() {
            if i > 0 {
                b.push(b',');
            }
            push_str(b, k.as_bytes());
            b.push(b':');
            push_str(b, v.as_bytes());
        }
        b.extend_from_slice(b"},\"ifaces\":[");
        for (i, (n, _, _)) in si.ifaces.iter().enumerate() {
            if i > 0 {
                b.push(b',');
            }
            push_str(b, n.as_bytes());
        }
        b.extend_from_slice(b"],\"link_mbps\":{");
        let mut first = true;
        for (n, _, speed) in &si.ifaces {
            if let Some(v) = speed {
                if !first {
                    b.push(b',');
                }
                first = false;
                push_str(b, n.as_bytes());
                b.push(b':');
                push_i64(b, *v);
            }
        }
        b.extend_from_slice(b"},\"transport\":{");
        for (i, (n, t, _)) in si.ifaces.iter().enumerate() {
            if i > 0 {
                b.push(b',');
            }
            push_str(b, n.as_bytes());
            b.push(b':');
            push_str(b, t.as_str().as_bytes());
        }
        b.extend_from_slice(b"},\"net_hz\":");
        // Display for f64 is the shortest round-trip decimal with no
        // exponent, the same digits as Go's FormatFloat(x, 'f', -1, 64).
        write!(b, "{}", si.net_hz)?;
        b.extend_from_slice(b",\"clock\":\"monotonic\",\"mono_origin_ns\":");
        push_i64(b, si.mono_origin);
        b.push(b'}');
        self.emit()
    }

    /// Writes every sample after the last one written, with a lost line
    /// before any gap of overwritten samples. Returns samples written.
    pub fn drain(&mut self, ring: &Ring) -> io::Result<usize> {
        let mut total = 0;
        loop {
            let (n, lost) = ring.since(self.after, &mut self.batch);
            // The sampler queues a sample's glitches before pushing it, so
            // every sample since returned has its glitches queued by now.
            self.take_glitches();
            if lost > 0 && n > 0 {
                self.lost += lost;
                let t = self.wall(self.batch[0].t);
                let b = &mut self.line;
                b.clear();
                b.extend_from_slice(b"{\"t\":");
                push_t(b, t);
                b.extend_from_slice(b",\"src\":\"meta\",\"event\":\"lost\",\"samples\":");
                push_u64(b, lost);
                b.push(b'}');
                self.emit()?;
            }
            if n == 0 {
                return Ok(total);
            }
            for i in 0..n {
                let t = self.batch[i].t;
                // Glitches of samples that were overwritten come first.
                self.write_glitches(t, false)?;
                let wall = self.wall(t);
                self.line.clear();
                push_sample(&mut self.line, wall, &self.batch[i]);
                self.w.write_all(&self.line)?;
                self.write_glitches(t, true)?;
                self.after = self.batch[i].seq;
            }
            self.line.clear();
            total += n;
        }
    }

    pub fn flush(&mut self) -> io::Result<()> {
        self.w.flush()
    }

    pub fn lost(&self) -> u64 {
        self.lost
    }

    /// Writes any glitch lines still pending, then the end line, and
    /// flushes.
    pub fn end(&mut self, e: &EndInfo) -> io::Result<()> {
        self.take_glitches();
        self.write_glitches(e.mono_ns, true)?;
        let t = self.wall(e.mono_ns);
        let lost = self.lost;
        let b = &mut self.line;
        b.clear();
        b.extend_from_slice(b"{\"t\":");
        push_t(b, t);
        b.extend_from_slice(b",\"src\":\"meta\",\"event\":\"end\",\"samples\":");
        push_u64(b, e.samples);
        b.extend_from_slice(b",\"missed_deadlines\":");
        push_u64(b, e.missed);
        b.extend_from_slice(b",\"read_errors\":");
        push_u64(b, e.read_errors);
        b.extend_from_slice(b",\"malformed_lines\":");
        push_u64(b, e.malformed);
        b.extend_from_slice(b",\"degraded_gaps\":");
        push_u64(b, e.degraded);
        b.extend_from_slice(b",\"lost_samples\":");
        push_u64(b, lost);
        b.push(b'}');
        self.emit()?;
        self.w.flush()
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn t_format() {
        for (ns, want) in [
            (1_764_700_000_000_000_000, "1764700000.000000000"),
            (1_764_700_000_123_456_789, "1764700000.123456789"),
            (999_999_999, "0.999999999"),
            (0, "0.000000000"),
        ] {
            let mut b = Vec::new();
            push_t(&mut b, ns);
            assert_eq!(String::from_utf8(b).unwrap(), want);
        }
    }

    #[test]
    fn string_escaping() {
        let cases: [(&[u8], &str); 5] = [
            (b"eth0", "\"eth0\""),
            (b"we\"ird\\", "\"we\\\"ird\\\\\""),
            (b"a\x01b\x7f", "\"a\\u0001b\\u007f\""),
            (b"\xff\xfe", "\"\\u00ff\\u00fe\""),
            (b"caf\xc3\xa9", "\"caf\\u00c3\\u00a9\""),
        ];
        for (input, want) in cases {
            let mut b = Vec::new();
            push_str(&mut b, input);
            assert_eq!(String::from_utf8(b).unwrap(), want);
        }
    }

    #[test]
    fn net_hz_matches_go() {
        for (hz, want) in [
            (100.0, "100"),
            (0.5, "0.5"),
            (333.3, "333.3"),
            (0.00001, "0.00001"),
        ] {
            assert_eq!(format!("{hz}"), want);
        }
    }
}
