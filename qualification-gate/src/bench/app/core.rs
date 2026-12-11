
#[derive(Debug, thiserror::Error)]
pub enum Error {
    #[error("not valid JSON: {0}")]
    Json(#[from] serde_json::Error),
    #[error("nothing with id {0}")]
    Missing(u64),
}

pub fn round_trip(id: u64) -> Result<Core0, Error> {
    let text = serde_json::to_string(&Core0::make(id))?;
    Ok(serde_json::from_str(&text)?)
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn a_record_survives_json() {
        assert_eq!(round_trip(7).unwrap(), Core0::make(7));
        assert_eq!(Core0::tag(), "Core0");
    }
}
