//! The agent's YAML config (same keys and defaults as internal/config).

use serde::Deserialize;

#[derive(Debug, Deserialize, Default)]
#[serde(default)]
pub struct File {
    pub agent: Agent,
    pub network: Network,
    pub sampler: SamplerCfg,
}

#[derive(Debug, Deserialize)]
#[serde(default)]
pub struct Agent {
    pub listen_address: String,
}
impl Default for Agent {
    fn default() -> Self {
        Agent {
            listen_address: ":9100".into(),
        }
    }
}

#[derive(Debug, Deserialize, Default)]
#[serde(default)]
pub struct Network {
    pub include_interfaces: Vec<String>,
}

#[derive(Debug, Deserialize)]
#[serde(default)]
pub struct SamplerCfg {
    pub rate_hz: f64,
    pub buffer_seconds: f64,
}
impl Default for SamplerCfg {
    fn default() -> Self {
        SamplerCfg {
            rate_hz: 100.0,
            buffer_seconds: 30.0,
        }
    }
}

/// Reads and parses path. An empty file gives the defaults. Unknown keys are
/// ignored and keys are matched exactly. Numbers must be YAML numbers (a
/// quoted "100" is an error), as in the Go agent since O11 (TESTING K07).
pub fn load(path: &str) -> Result<File, String> {
    let raw = std::fs::read_to_string(path).map_err(|e| format!("read config {path:?}: {e}"))?;
    if raw.trim().is_empty() {
        return Ok(File::default());
    }
    serde_yaml_ng::from_str(&raw).map_err(|e| format!("parse config {path:?}: {e}"))
}
