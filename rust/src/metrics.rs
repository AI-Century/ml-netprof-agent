//! Prometheus text exposition of the NIC and sampler series
//! (docs/CONTRACT.md §6). Same names, help and labels as the Go agent's
//! collector/netio.go and sampler/metrics.go.

use crate::ring::{Ring, Sample};
use crate::sampler::Counters;
use std::fmt::Write;
use std::sync::Arc;
use std::sync::atomic::Ordering::Relaxed;

/// What /metrics reads: shared counters and the ring, plus fixed settings.
#[derive(Clone)]
pub struct Exporter {
    pub counters: Arc<Counters>,
    pub ring: Arc<Ring>,
    pub rate_hz: f64,
    pub degraded_gap_ns: i64,
}

/// Interface name as a label value: each byte that is not part of a valid
/// UTF-8 sequence becomes U+FFFD, one per byte (the Go agent's labelSafe).
pub fn label_utf8(mut b: &[u8]) -> String {
    let mut out = String::with_capacity(b.len());
    loop {
        match std::str::from_utf8(b) {
            Ok(s) => {
                out.push_str(s);
                return out;
            }
            Err(e) => {
                let good = e.valid_up_to();
                out.push_str(std::str::from_utf8(&b[..good]).unwrap_or_default());
                out.push(char::REPLACEMENT_CHARACTER);
                b = &b[good + 1..];
            }
        }
    }
}

fn escape_label(out: &mut String, v: &str) {
    for c in v.chars() {
        match c {
            '\\' => out.push_str("\\\\"),
            '"' => out.push_str("\\\""),
            '\n' => out.push_str("\\n"),
            _ => out.push(c),
        }
    }
}

fn family(out: &mut String, name: &str, typ: &str, help: &str) {
    let _ = writeln!(out, "# HELP {name} {help}");
    let _ = writeln!(out, "# TYPE {name} {typ}");
}

fn plain(out: &mut String, name: &str, typ: &str, help: &str, v: f64) {
    family(out, name, typ, help);
    let _ = writeln!(out, "{name} {v}");
}

impl Exporter {
    /// The exposition text. `scratch` is reused between scrapes.
    pub fn render(&self, scratch: &mut Sample) -> String {
        let c = &self.counters;
        let mut out = String::with_capacity(4096);
        let counter =
            |out: &mut String, n: &str, h: &str, v: u64| plain(out, n, "counter", h, v as f64);
        let gauge = |out: &mut String, n: &str, h: &str, v: f64| plain(out, n, "gauge", h, v);
        counter(
            &mut out,
            "ml_sampler_samples_total",
            "Samples read and stored in the ring buffer.",
            c.samples.load(Relaxed),
        );
        counter(
            &mut out,
            "ml_sampler_missed_deadlines_total",
            "Sampling deadlines whose whole period passed without a read starting.",
            c.missed.load(Relaxed),
        );
        counter(
            &mut out,
            "ml_sampler_read_errors_total",
            "Counter reads that failed; nothing was stored for them.",
            c.read_errors.load(Relaxed),
        );
        counter(
            &mut out,
            "ml_sampler_degraded_gaps_total",
            "Gaps between consecutive stored samples longer than the degraded-gap threshold.",
            c.degraded.load(Relaxed),
        );
        counter(
            &mut out,
            "ml_net_malformed_lines_total",
            "Lines of /proc/net/dev rejected as malformed; the interface on that line was left out of that sample.",
            c.malformed.load(Relaxed),
        );
        let glitches = c.glitch_counts();
        if !glitches.is_empty() {
            let name = "ml_net_counter_glitches_total";
            family(
                &mut out,
                name,
                "counter",
                "Byte counter steps faster than the interface's link speed (O9); the raw values are kept. Only interfaces with a glitch have a series.",
            );
            for (n, counts) in glitches {
                let iface = label_utf8(n.as_bytes());
                for (dir, v) in [("rx", counts[0]), ("tx", counts[1])] {
                    if v == 0 {
                        continue;
                    }
                    out.push_str(name);
                    out.push_str("{direction=\"");
                    out.push_str(dir);
                    out.push_str("\",interface=\"");
                    escape_label(&mut out, &iface);
                    let _ = writeln!(out, "\"}} {}", v as f64);
                }
            }
        }
        gauge(
            &mut out,
            "ml_sampler_rate_hz",
            "Configured sampling rate.",
            self.rate_hz,
        );
        gauge(
            &mut out,
            "ml_sampler_buffer_capacity_samples",
            "Number of samples the ring buffer holds.",
            self.ring.cap() as f64,
        );
        gauge(
            &mut out,
            "ml_sampler_degraded_gap_threshold_seconds",
            "Gap length above which a gap counts as degraded.",
            self.degraded_gap_ns as f64 / 1e9,
        );
        let last = c.last_t.load(Relaxed);
        if last != 0 {
            gauge(
                &mut out,
                "ml_sampler_last_sample_monotonic_seconds",
                "Monotonic timestamp of the newest stored sample (CLOCK_MONOTONIC on Linux).",
                last as f64 / 1e9,
            );
        }
        if self.ring.latest(scratch) && !scratch.stats.is_empty() {
            for (name, help, pick) in [
                (
                    "ml_net_interface_bytes_total",
                    "Total bytes transferred on a network interface, labeled by transport technology and direction.",
                    true,
                ),
                (
                    "ml_net_interface_packets_total",
                    "Total packets transferred on a network interface, labeled by transport technology and direction.",
                    false,
                ),
            ] {
                family(&mut out, name, "counter", help);
                for st in &scratch.stats {
                    let iface = label_utf8(st.name.as_bytes());
                    for (dir, v) in [
                        ("rx", if pick { st.rx_bytes } else { st.rx_packets }),
                        ("tx", if pick { st.tx_bytes } else { st.tx_packets }),
                    ] {
                        out.push_str(name);
                        out.push_str("{direction=\"");
                        out.push_str(dir);
                        out.push_str("\",interface=\"");
                        escape_label(&mut out, &iface);
                        out.push_str("\",transport=\"");
                        out.push_str(st.transport.as_str());
                        let _ = writeln!(out, "\"}} {}", v as f64);
                    }
                }
            }
        }
        out
    }
}

#[cfg(test)]
mod tests {
    use super::label_utf8;

    #[test]
    fn invalid_utf8_one_replacement_per_byte() {
        let r = char::REPLACEMENT_CHARACTER;
        assert_eq!(label_utf8(b"eth0"), "eth0");
        assert_eq!(label_utf8(b"bad\xff\xfe"), format!("bad{r}{r}"));
        assert_eq!(label_utf8(b"half\xe2\x82"), format!("half{r}{r}"));
        assert_eq!(label_utf8("café".as_bytes()), "café");
    }
}
