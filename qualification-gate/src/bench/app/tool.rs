
/// Prints a record as JSON.
#[derive(Parser)]
struct Args {
    #[arg(long, default_value_t = 7)]
    id: u64,
}

fn main() {
    let args = Args::parse();
    let record = core_types::round_trip(args.id).expect("a record");
    println!("{}", serde_json::to_string(&record).expect("JSON"));
    let _ = Tool0::make(args.id).weight();
}

#[cfg(test)]
mod tests {
    #[test]
    fn a_tool_record_has_weight() {
        assert!(super::Tool0::make(3).weight() > 0);
    }
}
