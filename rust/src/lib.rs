//! Rust NIC collector for ml-netprof (AI-Century fork).
//!
//! A port of the Go agent's NIC path, held to the same behaviour
//! (docs/CONTRACT.md) by the shared conformance suite (conformance/). Each
//! module says which Go file it ports. The sampling loop runs on one thread,
//! sleeps on absolute CLOCK_MONOTONIC deadlines and stores raw integers in a
//! preallocated ring; JSON formatting and /metrics happen on other threads.
#![forbid(unsafe_code)]

pub mod clock;
pub mod config;
pub mod gpu;
pub mod http;
pub mod jsonl;
pub mod metrics;
pub mod netio;
pub mod replay;
pub mod ring;
pub mod sampler;

/// Written to the JSONL start line.
pub const VERSION: &str = env!("CARGO_PKG_VERSION");
