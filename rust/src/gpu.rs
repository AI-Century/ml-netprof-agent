//! GPU telemetry behind a trait, so it can be tested without a GPU.
//!
//! Status: the trait, a mock and the "missing" report are here; NVML through
//! nvml-wrapper (loaded at run time) and the GPU polling loop come after the
//! NIC path, as do DCGM and InfiniBand. A fully static musl binary cannot
//! dlopen the glibc libnvidia-ml.so, so the NVML build will be a separate,
//! dynamically linked binary.

/// One GPU reading. None means the driver did not report that field.
#[derive(Clone, Debug, Default, PartialEq)]
pub struct GpuSample {
    pub power_w: Option<f64>,
    pub sm_pct: Option<f64>,
    pub mem_used_mib: Option<f64>,
    pub sm_mhz: Option<f64>,
    pub mem_mhz: Option<f64>,
    pub throttle_mask: Option<u64>,
}

pub trait GpuSource {
    fn device_count(&self) -> usize;
    fn sample(&mut self, index: usize) -> GpuSample;
}

/// Finds a GPU source, or says why there is none (written to the start
/// line's "missing" map).
pub fn probe() -> Result<Box<dyn GpuSource + Send>, String> {
    Err("nvml: this build has no NVML support yet (NIC-only collector)".into())
}

/// A scripted GPU source for tests.
pub struct MockGpu {
    pub devices: Vec<Vec<GpuSample>>,
    pub calls: Vec<usize>,
}

impl GpuSource for MockGpu {
    fn device_count(&self) -> usize {
        self.devices.len()
    }
    fn sample(&mut self, index: usize) -> GpuSample {
        let calls = &mut self.calls[index];
        let script = &self.devices[index];
        let s = script[(*calls).min(script.len() - 1)].clone();
        *calls += 1;
        s
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn absent_nvml_is_reported_not_fatal() {
        let err = probe().err().expect("no NVML in this build");
        assert!(err.starts_with("nvml:"));
    }

    #[test]
    fn mock_reports_missing_fields_as_none() {
        let mut m = MockGpu {
            devices: vec![vec![GpuSample {
                power_w: Some(120.5),
                sm_pct: None,
                ..Default::default()
            }]],
            calls: vec![0],
        };
        assert_eq!(m.device_count(), 1);
        let s = m.sample(0);
        assert_eq!(s.power_w, Some(120.5));
        assert_eq!(s.sm_pct, None);
    }
}
