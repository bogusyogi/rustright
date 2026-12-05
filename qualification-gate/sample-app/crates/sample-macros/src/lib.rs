//! A procedural macro with no dependencies, so the sample has a crate that is built for the
//! host and run by the compiler.

use proc_macro::{Literal, TokenStream, TokenTree};

/// Turns a string literal into the same text in capitals, at compile time.
#[proc_macro]
pub fn shout(input: TokenStream) -> TokenStream {
    let text = input.to_string();
    let inner = text.trim().trim_matches('"').to_uppercase();
    TokenTree::Literal(Literal::string(&inner)).into()
}
