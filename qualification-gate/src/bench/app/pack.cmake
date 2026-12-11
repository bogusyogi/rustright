# The package: the program, copied by a native tool into the build folder.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/cli" "${target}/release/cli.exe")
if(NOT binary)
  message(FATAL_ERROR "no cli in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
