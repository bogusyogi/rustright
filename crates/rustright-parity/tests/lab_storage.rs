//! The parity harness must satisfy the same storage guard as the installed broker.

use rustright_parity::Host;
use std::path::Path;

#[test]
fn default_lab_control_and_compiler_temp_stay_on_the_managed_volume() {
    for host in [Host::macos(), Host::windows("D:/")] {
        assert!(host.control_parent.starts_with(&host.data_volume), "lab control/temp escaped managed volume: {:?}", host.control_parent);
        assert!(host.control_parent.join("01234567").join("tmp").starts_with(&host.data_volume));
    }
}

#[test]
fn mac_lab_gateway_socket_fits_without_using_internal_tmp() {
    let host = Host::macos();
    let control = host.control_parent.join("rr-lab-01234567");
    assert!(control.starts_with(Path::new("/Volumes/D")));
    let gateway = control.join("tmp").join("sccache-gateway.sock");
    assert!(gateway.as_os_str().len() < 100, "gateway cannot bind: {}", gateway.display());
    assert!(control.join("broker.sock").as_os_str().len() < 100);
}
