//go:build linux && nvlink

package collector

// Tests D01-D08 of docs/TESTING.md §D: the NVLink and PCIe collectors over a
// fake DCGM, so they run without a GPU or libdcgm (the binary still links
// go-dcgm, which loads libdcgm only when DCGM is initialised).

import (
	"encoding/binary"
	"errors"
	"math"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/NVIDIA/go-dcgm/pkg/dcgm"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
)

// fakeDCGM serves fixed values and records each call.
type fakeDCGM struct {
	values []dcgm.FieldValue_v2
	err    error
	calls  int
	gotEnt []dcgm.GroupEntityPair
	gotFld []dcgm.Short
}

func (f *fakeDCGM) Latest(e []dcgm.GroupEntityPair, fl []dcgm.Short) ([]dcgm.FieldValue_v2, error) {
	f.calls++
	f.gotEnt, f.gotFld = e, fl
	return f.values, f.err
}

func gpus(ids ...uint) []dcgm.GroupEntityPair {
	out := make([]dcgm.GroupEntityPair, len(ids))
	for i, id := range ids {
		out[i] = dcgm.GroupEntityPair{EntityGroupId: dcgm.FE_GPU, EntityId: id}
	}
	return out
}

func intVal(gpu uint, field dcgm.Short, n int64) dcgm.FieldValue_v2 {
	v := dcgm.FieldValue_v2{EntityGroupId: dcgm.FE_GPU, EntityID: gpu, FieldID: field, FieldType: dcgm.DCGM_FT_INT64}
	binary.NativeEndian.PutUint64(v.Value[:8], uint64(n))
	return v
}

func floatVal(gpu uint, field dcgm.Short, f float64) dcgm.FieldValue_v2 {
	v := dcgm.FieldValue_v2{EntityGroupId: dcgm.FE_GPU, EntityID: gpu, FieldID: field, FieldType: dcgm.DCGM_FT_DOUBLE}
	binary.NativeEndian.PutUint64(v.Value[:8], math.Float64bits(f))
	return v
}

// gather runs one Collect and returns "name{labels} value" lines, sorted.
func gather(t *testing.T, c prometheus.Collector) []string {
	t.Helper()
	ch := make(chan prometheus.Metric, 1024)
	c.Collect(ch)
	close(ch)
	var out []string
	for m := range ch {
		var pb dto.Metric
		if err := m.Write(&pb); err != nil {
			t.Fatal(err)
		}
		name := m.Desc().String()
		name = name[strings.Index(name, `"`)+1:]
		name = name[:strings.Index(name, `"`)]
		var l []string
		for _, lp := range pb.GetLabel() {
			l = append(l, lp.GetName()+"="+lp.GetValue())
		}
		out = append(out, name+"{"+strings.Join(l, ",")+"} "+
			strconv.FormatFloat(pb.GetGauge().GetValue(), 'f', -1, 64))
	}
	sort.Strings(out)
	return out
}

func eq(t *testing.T, got []string, want ...string) {
	t.Helper()
	sort.Strings(want)
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// D01: one gauge per GPU, link and direction, from one call for all GPUs
// and all fields.
func TestD01NVLinkLatestValues(t *testing.T) {
	f := &fakeDCGM{values: []dcgm.FieldValue_v2{
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L0, 100),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L0, 200),
		intVal(1, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L11, 300),
		intVal(70, dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L5, 7),
	}}
	c := newNVLinkCollector(f, gpus(0, 1, 70))
	eq(t, gather(t, c),
		"ml_nvlink_bandwidth_kbps{direction=rx,gpu_index=0,link_index=0} 200",
		"ml_nvlink_bandwidth_kbps{direction=rx,gpu_index=70,link_index=5} 7",
		"ml_nvlink_bandwidth_kbps{direction=tx,gpu_index=0,link_index=0} 100",
		"ml_nvlink_bandwidth_kbps{direction=tx,gpu_index=1,link_index=11} 300",
	)
	if f.calls != 1 || len(f.gotEnt) != 3 || len(f.gotFld) != len(nvlinkAllFields) {
		t.Fatalf("want 1 call for 3 GPUs and %d fields, got %d calls, %d GPUs, %d fields",
			len(nvlinkAllFields), f.calls, len(f.gotEnt), len(f.gotFld))
	}
}

// D02: a value DCGM marks as failed, or one of its sentinels (blank, not
// found, not supported, not permissioned), is not exported.
func TestD02SkipsFailedAndBlankValues(t *testing.T) {
	failed := intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L1, 5)
	failed.Status = -6
	f := &fakeDCGM{values: []dcgm.FieldValue_v2{
		failed,
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L2, dcgm.DCGM_FT_INT64_BLANK),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L3, dcgm.DCGM_FT_INT64_NOT_FOUND),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L4, dcgm.DCGM_FT_INT64_NOT_SUPPORTED),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L5, dcgm.DCGM_FT_INT64_NOT_PERMISSIONED),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L6, 0),
	}}
	eq(t, gather(t, newNVLinkCollector(f, gpus(0))),
		"ml_nvlink_bandwidth_kbps{direction=tx,gpu_index=0,link_index=6} 0")
}

// D03: fields the collector did not ask for, or of a type it does not read,
// are ignored.
func TestD03IgnoresUnknownFields(t *testing.T) {
	str := intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L0, 1)
	str.FieldType = dcgm.DCGM_FT_STRING
	f := &fakeDCGM{values: []dcgm.FieldValue_v2{
		str,
		intVal(0, dcgm.DCGM_FI_PROF_PCIE_TX_BYTES, 9),
		intVal(0, dcgm.DCGM_FI_DEV_NVLINK_RX_BANDWIDTH_L1, 4),
	}}
	eq(t, gather(t, newNVLinkCollector(f, gpus(0))),
		"ml_nvlink_bandwidth_kbps{direction=rx,gpu_index=0,link_index=1} 4")
}

// D04: when DCGM fails, the scrape has no NVLink series and does not panic.
func TestD04SourceErrorEmitsNothing(t *testing.T) {
	f := &fakeDCGM{values: []dcgm.FieldValue_v2{intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L0, 1)},
		err: errors.New("DCGM_ST_CONNECTION_NOT_VALID")}
	eq(t, gather(t, newNVLinkCollector(f, gpus(0))))
}

// D05: a collector for a host without NVLink, or with no GPUs, emits nothing
// and does not call DCGM.
func TestD05NoNVLinkOrNoGPUs(t *testing.T) {
	eq(t, gather(t, &NVLinkCollector{bwDesc: newNVLinkDesc()}))
	f := &fakeDCGM{}
	eq(t, gather(t, newNVLinkCollector(f, nil)))
	if f.calls != 0 {
		t.Fatalf("DCGM called %d times with no GPUs", f.calls)
	}
}

// D06: PCIe reads the latest TX and RX bytes per GPU, int or double.
func TestD06PCIeLatestValues(t *testing.T) {
	f := &fakeDCGM{values: []dcgm.FieldValue_v2{
		intVal(0, dcgm.DCGM_FI_PROF_PCIE_TX_BYTES, 1000),
		floatVal(0, dcgm.DCGM_FI_PROF_PCIE_RX_BYTES, 2500.5),
		intVal(1, dcgm.DCGM_FI_PROF_PCIE_TX_BYTES, dcgm.DCGM_FT_INT64_BLANK),
		floatVal(1, dcgm.DCGM_FI_PROF_PCIE_RX_BYTES, dcgm.DCGM_FT_FP64_BLANK),
	}}
	c := newPCIeCollector(f, gpus(0, 1))
	eq(t, gather(t, c),
		"ml_pcie_bandwidth_bytes_per_sec{direction=rx,gpu_index=0} 2500.5",
		"ml_pcie_bandwidth_bytes_per_sec{direction=tx,gpu_index=0} 1000",
	)
	if f.calls != 1 || len(f.gotFld) != 2 {
		t.Fatalf("want 1 call for 2 fields, got %d calls, %d fields", f.calls, len(f.gotFld))
	}
	f.err = errors.New("boom")
	eq(t, gather(t, c))
}

// D07: labels for GPU and link IDs, including IDs past the precomputed ones.
func TestD07IDLabels(t *testing.T) {
	for _, id := range []uint{0, 9, 17, 63, 64, 1000} {
		if got, want := idLabel(id), strconv.FormatUint(uint64(id), 10); got != want {
			t.Errorf("idLabel(%d) = %q, want %q", id, got, want)
		}
	}
}

// D08: reading a value does not allocate (FieldValue_v2 is over 4 KB, and
// its own Int64 method copies it).
func TestD08ValueReadDoesNotAllocate(t *testing.T) {
	v := intVal(0, dcgm.DCGM_FI_DEV_NVLINK_TX_BANDWIDTH_L0, 42)
	if a := testing.AllocsPerRun(100, func() {
		if n, ok := dcgmNumber(&v); !ok || n != 42 {
			t.Fatal("bad read")
		}
	}); a != 0 {
		t.Fatalf("%v allocs", a)
	}
}
