//! Constants generated from the files in data/.
include!(concat!(env!("OUT_DIR"), "/data.rs"));

/// The weight of the generated text.
pub fn weight() -> u64 {
    (GREETING.len() + MOTTO.len()) as u64
}
