//! The derive the sample's crates share.
use proc_macro::{TokenStream, TokenTree};

/// `describe()` on a struct returns the struct's name.
#[proc_macro_derive(Describe)]
pub fn derive_describe(input: TokenStream) -> TokenStream {
    let mut tokens = input.into_iter();
    let mut name = None;
    for token in tokens.by_ref() {
        if matches!(&token, TokenTree::Ident(ident) if ident.to_string() == "struct") {
            if let Some(TokenTree::Ident(ident)) = tokens.next() {
                name = Some(ident.to_string());
            }
            break;
        }
    }
    let name = name.expect("Describe is for structs");
    format!("impl {name} {{ pub fn describe() -> &'static str {{ \"{name}\" }} }}")
        .parse()
        .expect("valid tokens")
}
