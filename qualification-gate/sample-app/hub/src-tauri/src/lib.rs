//! The hub's Tauri shell: a window over the frontend in ../dist, which is
//! compiled into the program.
include!(concat!(env!("OUT_DIR"), "/native.rs"));

/// What the hub reports: the engine's weight and the part cmake made.
pub fn summary() -> String {
    format!("hub {} {}", engine::weight(), NATIVE)
}

#[tauri::command]
fn hub_summary() -> String {
    summary()
}

/// Opens the window. The tests do not call it: they need no display.
pub fn run() {
    tauri::Builder::default()
        .invoke_handler(tauri::generate_handler![hub_summary])
        .run(tauri::generate_context!())
        .expect("the hub failed to start");
}

#[cfg(test)]
mod tests {
    #[test]
    fn the_summary_names_the_native_part() {
        assert!(super::summary().ends_with(super::NATIVE));
    }
}
