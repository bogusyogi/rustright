# The hub's native build step, run by its build script with OUT set to
# OUT_DIR: native.txt becomes a constant.
file(READ "${CMAKE_CURRENT_LIST_DIR}/native.txt" word)
string(STRIP "${word}" word)
file(WRITE "${OUT}/native.rs" "/// Made by cmake.\npub const NATIVE: &str = \"${word}\";\n")
