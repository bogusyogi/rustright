//! The tools workspace's binary.

fn main() {
    println!(
        "tools {}",
        tools_d::weight() + tools_e::weight() + tools_g::weight()
    );
}
