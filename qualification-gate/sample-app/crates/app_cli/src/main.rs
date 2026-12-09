//! The command-line app.

fn main() {
    let total = l4_a::weight() + l4_b::weight() + shell::weight();
    if cfg!(feature = "loud") {
        println!("TOTAL {total}");
    } else {
        println!("total {total}");
    }
}
