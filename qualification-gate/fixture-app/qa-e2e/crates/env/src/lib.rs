#![forbid(unsafe_code)]

use std::ffi::{OsStr, OsString};

pub fn var_os<K: AsRef<OsStr>>(name: K) -> Option<OsString> {
    std::env::var_os(name)
}
