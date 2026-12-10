// The hub's frontend: asks the shell for its summary.
const { invoke } = window.__TAURI__.core;
invoke("hub_summary").then((text) => {
  document.getElementById("summary").textContent = text;
});
