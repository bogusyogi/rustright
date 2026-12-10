use std::{path::Path, thread, time::Duration, time::Instant};

/// Waits while the file SAMPLE_HOLD names exists (at most two minutes), so a
/// test of the gate can keep this test lane busy.
#[test]
fn waits_while_asked_to() {
    if let Ok(path) = std::env::var("SAMPLE_HOLD") {
        let started = Instant::now();
        while Path::new(&path).exists() && started.elapsed() < Duration::from_secs(120) {
            thread::sleep(Duration::from_millis(50));
        }
    }
    assert!(l4_b::weight() > 0);
}
