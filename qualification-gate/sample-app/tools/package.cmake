# The tools workspace's package, made by a native build tool: the tools
# binary and what it prints. The gate counts cmake under the machine's
# allowance. Run by the package step with the gate's CARGO_TARGET_DIR.
set(target "$ENV{CARGO_TARGET_DIR}")
file(GLOB binary "${target}/release/tools_f" "${target}/release/tools_f.exe")
if(NOT binary)
  message(FATAL_ERROR "no tools_f in ${target}/release")
endif()
file(REMOVE_RECURSE "${target}/package")
file(COPY ${binary} DESTINATION "${target}/package")
execute_process(COMMAND ${binary} OUTPUT_FILE "${target}/package/weight.txt" RESULT_VARIABLE failed)
if(failed)
  message(FATAL_ERROR "tools_f failed: ${failed}")
endif()
