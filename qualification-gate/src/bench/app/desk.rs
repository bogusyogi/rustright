
fn main() {
    let record = core_types::round_trip(OWN).expect("a record");
    println!("{}{}", include_str!("../../dist/index.txt").trim(), record.weight() + Desk0::make(OWN).weight());
}
