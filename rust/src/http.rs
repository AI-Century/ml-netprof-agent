//! A minimal HTTP/1.1 server for /metrics and /healthz on its own thread,
//! using only std. One request per connection.

use crate::metrics::Exporter;
use crate::ring::Sample;
use std::io::{Read, Write};
use std::net::TcpListener;
use std::time::Duration;

/// Binds addr (":9100" means all interfaces) and serves until the process
/// exits.
pub fn serve(addr: &str, exp: Exporter) -> std::io::Result<std::thread::JoinHandle<()>> {
    let bind = if addr.starts_with(':') {
        format!("0.0.0.0{addr}")
    } else {
        addr.to_string()
    };
    let listener = TcpListener::bind(bind)?;
    std::thread::Builder::new().name("http".into()).spawn(move || {
        let mut scratch = Sample::default();
        for conn in listener.incoming().flatten() {
            let mut conn = conn;
            let _ = conn.set_read_timeout(Some(Duration::from_secs(5)));
            let mut buf = [0u8; 8192];
            let mut n = 0;
            while n < buf.len() {
                match conn.read(&mut buf[n..]) {
                    Ok(0) | Err(_) => break,
                    Ok(m) => {
                        n += m;
                        if buf[..n].windows(4).any(|w| w == b"\r\n\r\n") {
                            break;
                        }
                    }
                }
            }
            let path = std::str::from_utf8(&buf[..n]).ok().and_then(|r| r.split_whitespace().nth(1)).unwrap_or("");
            let (status, body) = match path {
                "/metrics" => ("200 OK", exp.render(&mut scratch)),
                "/healthz" => ("200 OK", String::new()),
                _ => ("404 Not Found", "not found\n".into()),
            };
            let _ = write!(
                conn,
                "HTTP/1.1 {status}\r\nContent-Type: text/plain; version=0.0.4; charset=utf-8\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{body}",
                body.len()
            );
        }
    })
}
