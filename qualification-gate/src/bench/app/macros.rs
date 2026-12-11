use proc_macro::TokenStream;

/// Adds `fn tag() -> &'static str` with the item's name.
#[proc_macro_attribute]
pub fn tagged(_attr: TokenStream, item: TokenStream) -> TokenStream {
    let mut name = String::new();
    let mut next = false;
    for token in item.clone() {
        let text = token.to_string();
        if next {
            name = text;
            break;
        }
        next = text == "struct";
    }
    let more: TokenStream = format!(
        "impl {name} {{ pub fn tag() -> &'static str {{ \"{name}\" }} }}"
    )
    .parse()
    .unwrap();
    let mut out = item;
    out.extend(more);
    out
}
