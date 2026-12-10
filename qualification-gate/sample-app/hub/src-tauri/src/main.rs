//! The hub's program. `hub_app --summary` prints what it reports, with no window.

fn main() {
    if std::env::args().any(|arg| arg == "--summary") {
        println!("{}", hub_app_lib::summary());
        return;
    }
    hub_app_lib::run();
}
