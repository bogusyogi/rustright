
pub async fn total(pattern: String, upto: u64) -> usize {
    let (send, mut recv) = tokio::sync::mpsc::channel(8);
    let worker = tokio::spawn(async move {
        for found in store::find(&pattern, upto) {
            if send.send(found.weight()).await.is_err() {
                break;
            }
        }
    });
    let mut sum = 0;
    while let Some(weight) = recv.recv().await {
        sum += weight;
    }
    worker.await.expect("the worker ends");
    sum + core_types::OWN as usize + store::OWN as usize - 2
}

#[cfg(test)]
mod tests {
    #[tokio::test]
    async fn adds_up() {
        assert!(super::total("-1[0-9]$".into(), 30).await > 0);
    }
}
