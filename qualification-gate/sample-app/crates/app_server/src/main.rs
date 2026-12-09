//! The server app, which answers once.

fn main() {
    println!(
        "serving {} with {}",
        l4_c::weight() + l4_d::weight(),
        envcfg::flavour()
    );
}
