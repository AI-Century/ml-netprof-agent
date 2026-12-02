// Package jsonl writes sampler output as JSON lines in compute-sweep's
// tracer format (version 1), so compute-sweep fingerprint and dataset read
// it unchanged. Added in the AI-Century fork; the exact byte format is in
// docs/CONTRACT.md §5 and is shared with the Rust collector.
//
// Lines are built by hand rather than with encoding/json so that key order,
// integer printing and the timestamp format are fixed and allocation-free,
// and the Rust collector can print the same bytes.
package jsonl

import (
	"bufio"
	"io"
	"strconv"

	"github.com/AI-Century/ml-netprof-agent/internal/sampler"
)

// TracerVersion is the compute-sweep tracer row format we write.
const TracerVersion = 1

// StartInfo is the content of the start line.
type StartInfo struct {
	Collector, CollectorVersion string
	Ifaces                      []string
	// LinkMbps and Transport are keyed by interface; keys are written in
	// Ifaces order and interfaces missing from LinkMbps are left out.
	LinkMbps   map[string]int64
	Transport  map[string]string
	NetHz      float64
	MonoOrigin int64 // monotonic ns at the sampler's origin
	WallOrigin int64 // Unix ns read at the same moment
}

// EndInfo is the content of the end line (lost_samples is added by the
// writer).
type EndInfo struct {
	MonoNs                                           int64
	Samples, Missed, ReadErrors, Malformed, Degraded uint64
}

// Writer drains a sampler.Ring into JSON lines.
type Writer struct {
	w          *bufio.Writer
	line       []byte
	batch      []sampler.Sample
	after      uint64
	lost       uint64
	monoOrigin int64
	wallOrigin int64

	// Glitch lines (O9): where to take events from, and the ones taken but
	// not yet written.
	glitches func([]sampler.GlitchEvent) []sampler.GlitchEvent
	pending  []sampler.GlitchEvent
}

// SetGlitchSource makes the writer write a glitch line for each event take
// returns (normally Sampler.TakeGlitchEvents), after the net rows of the
// sample it was found in.
func (w *Writer) SetGlitchSource(take func([]sampler.GlitchEvent) []sampler.GlitchEvent) {
	w.glitches = take
}

// AppendGlitch appends one glitch line, ending in '\n', to b.
func AppendGlitch(b []byte, wallNs int64, e *sampler.GlitchEvent) []byte {
	b = append(b, `{"t":`...)
	b = AppendT(b, wallNs)
	b = append(b, `,"mono_ns":`...)
	b = strconv.AppendInt(b, e.T, 10)
	b = append(b, `,"src":"meta","event":"glitch","dev":`...)
	b = AppendString(b, e.Name)
	b = append(b, `,"dir":"`...)
	b = append(b, e.DirName()...)
	b = append(b, `","delta":`...)
	b = strconv.AppendUint(b, e.Delta, 10)
	b = append(b, `,"elapsed_ns":`...)
	b = strconv.AppendInt(b, e.ElapsedNs, 10)
	b = append(b, `,"link_mbps":`...)
	b = strconv.AppendInt(b, e.LinkMbps, 10)
	return append(b, "}\n"...)
}

// writeGlitches writes the pending events with T < t, or T <= t when
// through is set, in order.
func (w *Writer) writeGlitches(t int64, through bool) error {
	n := 0
	for n < len(w.pending) && (w.pending[n].T < t || through && w.pending[n].T == t) {
		w.line = AppendGlitch(w.line[:0], w.wall(w.pending[n].T), &w.pending[n])
		if _, err := w.w.Write(w.line); err != nil {
			return err
		}
		n++
	}
	if n > 0 {
		w.pending = append(w.pending[:0], w.pending[n:]...)
	}
	return nil
}

// New returns a Writer on w. batch is how many samples it copies out of
// the ring at a time (at least 1).
func New(w io.Writer, batch int) *Writer {
	if batch < 1 {
		batch = 1
	}
	return &Writer{w: bufio.NewWriterSize(w, 1<<16), batch: make([]sampler.Sample, batch), line: make([]byte, 0, 512)}
}

// AppendT appends a wall time in Unix ns as <seconds>.<9 digits>.
func AppendT(b []byte, wallNs int64) []byte {
	if wallNs < 0 {
		b = append(b, '-')
		wallNs = -wallNs
	}
	b = strconv.AppendInt(b, wallNs/1e9, 10)
	b = append(b, '.')
	frac := wallNs % 1e9
	for div := int64(1e8); div > 0; div /= 10 {
		b = append(b, byte('0'+frac/div%10))
	}
	return b
}

// AppendString appends s as a JSON string with the contract's escaping:
// printable ASCII except '"' and '\' as is, those two backslash-escaped,
// every other byte as \u00XX.
func AppendString(b []byte, s string) []byte {
	const hex = "0123456789abcdef"
	b = append(b, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			b = append(b, '\\', c)
		case c >= 0x20 && c < 0x7f:
			b = append(b, c)
		default:
			b = append(b, '\\', 'u', '0', '0', hex[c>>4], hex[c&0xf])
		}
	}
	return append(b, '"')
}

func (w *Writer) wall(mono int64) int64 { return w.wallOrigin + (mono - w.monoOrigin) }

func (w *Writer) flushLine() error {
	w.line = append(w.line, '\n')
	_, err := w.w.Write(w.line)
	w.line = w.line[:0]
	return err
}

// Start writes the start line.
func (w *Writer) Start(si StartInfo) error {
	w.monoOrigin, w.wallOrigin = si.MonoOrigin, si.WallOrigin
	b := w.line[:0]
	b = append(b, `{"t":`...)
	b = AppendT(b, si.WallOrigin)
	b = append(b, `,"src":"meta","event":"start","tracer_version":`...)
	b = strconv.AppendInt(b, TracerVersion, 10)
	b = append(b, `,"collector":`...)
	b = AppendString(b, si.Collector)
	b = append(b, `,"collector_version":`...)
	b = AppendString(b, si.CollectorVersion)
	b = append(b, `,"sources":["net"],"missing":{},"ifaces":[`...)
	for i, n := range si.Ifaces {
		if i > 0 {
			b = append(b, ',')
		}
		b = AppendString(b, n)
	}
	b = append(b, `],"link_mbps":{`...)
	first := true
	for _, n := range si.Ifaces {
		v, ok := si.LinkMbps[n]
		if !ok {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = AppendString(b, n)
		b = append(b, ':')
		b = strconv.AppendInt(b, v, 10)
	}
	b = append(b, `},"transport":{`...)
	first = true
	for _, n := range si.Ifaces {
		v, ok := si.Transport[n]
		if !ok {
			continue
		}
		if !first {
			b = append(b, ',')
		}
		first = false
		b = AppendString(b, n)
		b = append(b, ':')
		b = AppendString(b, v)
	}
	b = append(b, `},"net_hz":`...)
	b = strconv.AppendFloat(b, si.NetHz, 'f', -1, 64)
	b = append(b, `,"clock":"monotonic","mono_origin_ns":`...)
	b = strconv.AppendInt(b, si.MonoOrigin, 10)
	b = append(b, '}')
	w.line = b
	return w.flushLine()
}

// AppendSample appends the net rows for one sample (one line per
// interface, each ending in '\n') to b.
func AppendSample(b []byte, wallNs int64, s *sampler.Sample) []byte {
	for i := range s.Stats {
		st := &s.Stats[i]
		b = append(b, `{"t":`...)
		b = AppendT(b, wallNs)
		b = append(b, `,"mono_ns":`...)
		b = strconv.AppendInt(b, s.T, 10)
		b = append(b, `,"src":"net","dev":`...)
		b = AppendString(b, st.Name)
		b = append(b, `,"rx_bytes":`...)
		b = strconv.AppendUint(b, st.RxBytes, 10)
		b = append(b, `,"tx_bytes":`...)
		b = strconv.AppendUint(b, st.TxBytes, 10)
		b = append(b, `,"rx_packets":`...)
		b = strconv.AppendUint(b, st.RxPackets, 10)
		b = append(b, `,"tx_packets":`...)
		b = strconv.AppendUint(b, st.TxPackets, 10)
		b = append(b, "}\n"...)
	}
	return b
}

// Drain writes every sample the ring holds after the last one written, and
// a lost line before any gap left by overwritten samples. It returns how
// many samples it wrote.
func (w *Writer) Drain(r *sampler.Ring) (int, error) {
	total := 0
	for {
		n, lost := r.Since(w.after, w.batch)
		// The sampler queues a sample's glitches before pushing it, so every
		// sample Since returned has its glitches in the queue by now.
		if w.glitches != nil {
			w.pending = w.glitches(w.pending)
		}
		if lost > 0 && n > 0 {
			w.lost += lost
			b := append(w.line[:0], `{"t":`...)
			b = AppendT(b, w.wall(w.batch[0].T))
			b = append(b, `,"src":"meta","event":"lost","samples":`...)
			b = strconv.AppendUint(b, lost, 10)
			b = append(b, '}')
			w.line = b
			if err := w.flushLine(); err != nil {
				return total, err
			}
		}
		if n == 0 {
			return total, nil
		}
		for i := 0; i < n; i++ {
			s := &w.batch[i]
			// Glitches of samples that were overwritten come first.
			if err := w.writeGlitches(s.T, false); err != nil {
				return total, err
			}
			w.line = AppendSample(w.line[:0], w.wall(s.T), s)
			if _, err := w.w.Write(w.line); err != nil {
				return total, err
			}
			if err := w.writeGlitches(s.T, true); err != nil {
				return total, err
			}
			w.after = s.Seq
		}
		total += n
	}
}

// Flush writes buffered lines to the underlying writer.
func (w *Writer) Flush() error { return w.w.Flush() }

// Lost returns how many samples were overwritten before the writer read
// them.
func (w *Writer) Lost() uint64 { return w.lost }

// End writes any glitch lines still pending, then the end line, and flushes.
func (w *Writer) End(e EndInfo) error {
	if w.glitches != nil {
		w.pending = w.glitches(w.pending)
	}
	if err := w.writeGlitches(e.MonoNs, true); err != nil {
		return err
	}
	b := append(w.line[:0], `{"t":`...)
	b = AppendT(b, w.wall(e.MonoNs))
	b = append(b, `,"src":"meta","event":"end","samples":`...)
	b = strconv.AppendUint(b, e.Samples, 10)
	b = append(b, `,"missed_deadlines":`...)
	b = strconv.AppendUint(b, e.Missed, 10)
	b = append(b, `,"read_errors":`...)
	b = strconv.AppendUint(b, e.ReadErrors, 10)
	b = append(b, `,"malformed_lines":`...)
	b = strconv.AppendUint(b, e.Malformed, 10)
	b = append(b, `,"degraded_gaps":`...)
	b = strconv.AppendUint(b, e.Degraded, 10)
	b = append(b, `,"lost_samples":`...)
	b = strconv.AppendUint(b, w.lost, 10)
	b = append(b, '}')
	w.line = b
	if err := w.flushLine(); err != nil {
		return err
	}
	return w.w.Flush()
}
