//! JSON that keeps the order its objects were written in, and prints as `JSON.stringify(value, null, 2)` does.
//!
//! `trusted-gate` edits a host config and writes the candidate back. The Node script did that with a parsed object, which keeps its keys in file order;
//! the workspace's `serde_json` sorts them, which would rewrite the whole file's order in the candidate. This is the small parser and printer that
//! keeps the order. Numbers are kept as the number they parse to, printed the way JavaScript prints an integer (a config holds integers); a duplicate key
//! keeps its first position and its last value, as a JavaScript object does.

#[derive(Debug, Clone, PartialEq)]
pub enum Json {
    Null,
    Bool(bool),
    /// The number as it prints.
    Number(String),
    String(String),
    Array(Vec<Json>),
    Object(Vec<(String, Json)>),
}

impl Json {
    pub fn parse(text: &str) -> Result<Json, String> {
        let mut parser = Parser { bytes: text.as_bytes(), at: 0 };
        parser.skip_space();
        let value = parser.value()?;
        parser.skip_space();
        if parser.at != parser.bytes.len() {
            return Err(format!("unexpected character at position {}", parser.at));
        }
        Ok(value)
    }

    pub fn get(&self, key: &str) -> Option<&Json> {
        match self {
            Json::Object(entries) => entries.iter().find(|(name, _)| name == key).map(|(_, value)| value),
            _ => None,
        }
    }

    pub fn get_mut(&mut self, key: &str) -> Option<&mut Json> {
        match self {
            Json::Object(entries) => entries.iter_mut().find(|(name, _)| name == key).map(|(_, value)| value),
            _ => None,
        }
    }

    /// Sets `key` on an object: in place when it is there, at the end when it is not.
    pub fn set(&mut self, key: &str, value: Json) -> Result<(), String> {
        let Json::Object(entries) = self else {
            return Err(format!("cannot set {key}: not a JSON object"));
        };
        match entries.iter_mut().find(|(name, _)| name == key) {
            Some(entry) => entry.1 = value,
            None => entries.push((key.to_owned(), value)),
        }
        Ok(())
    }

    pub fn text(value: &str) -> Json {
        Json::String(value.to_owned())
    }

    /// `JSON.stringify(self, null, 2)`.
    pub fn pretty(&self) -> String {
        let mut out = String::new();
        self.write(&mut out, 0);
        out
    }

    fn write(&self, out: &mut String, depth: usize) {
        match self {
            Json::Null => out.push_str("null"),
            Json::Bool(flag) => out.push_str(if *flag { "true" } else { "false" }),
            Json::Number(number) => out.push_str(number),
            Json::String(text) => out.push_str(&quoted(text)),
            Json::Array(items) if items.is_empty() => out.push_str("[]"),
            Json::Object(entries) if entries.is_empty() => out.push_str("{}"),
            Json::Array(items) => {
                out.push_str("[\n");
                for (index, item) in items.iter().enumerate() {
                    out.push_str(&"  ".repeat(depth + 1));
                    item.write(out, depth + 1);
                    out.push_str(if index + 1 == items.len() { "\n" } else { ",\n" });
                }
                out.push_str(&"  ".repeat(depth));
                out.push(']');
            }
            Json::Object(entries) => {
                out.push_str("{\n");
                for (index, (name, value)) in entries.iter().enumerate() {
                    out.push_str(&"  ".repeat(depth + 1));
                    out.push_str(&quoted(name));
                    out.push_str(": ");
                    value.write(out, depth + 1);
                    out.push_str(if index + 1 == entries.len() { "\n" } else { ",\n" });
                }
                out.push_str(&"  ".repeat(depth));
                out.push('}');
            }
        }
    }
}

fn quoted(text: &str) -> String {
    serde_json::to_string(text).unwrap_or_else(|_| "\"\"".to_owned())
}

/// A JSON number as JavaScript prints the number it parses to: an integer without a fraction or exponent, `null` for one that overflows.
fn number_text(lexeme: &str) -> Result<String, String> {
    let value: f64 = lexeme.parse().map_err(|_| format!("{lexeme} is not a number"))?;
    if !value.is_finite() {
        return Ok("null".to_owned());
    }
    if value == value.trunc() && value.abs() < 1e21 {
        return Ok(format!("{}", value as i128));
    }
    Ok(format!("{value}"))
}

struct Parser<'a> {
    bytes: &'a [u8],
    at: usize,
}

impl Parser<'_> {
    fn skip_space(&mut self) {
        while self.at < self.bytes.len() && matches!(self.bytes[self.at], b' ' | b'\t' | b'\n' | b'\r') {
            self.at += 1;
        }
    }

    fn peek(&self) -> Option<u8> {
        self.bytes.get(self.at).copied()
    }

    fn expect(&mut self, byte: u8) -> Result<(), String> {
        if self.peek() == Some(byte) {
            self.at += 1;
            Ok(())
        } else {
            Err(format!("expected '{}' at position {}", byte as char, self.at))
        }
    }

    fn literal(&mut self, word: &str, value: Json) -> Result<Json, String> {
        if self.bytes[self.at..].starts_with(word.as_bytes()) {
            self.at += word.len();
            Ok(value)
        } else {
            Err(format!("unexpected token at position {}", self.at))
        }
    }

    fn value(&mut self) -> Result<Json, String> {
        match self.peek() {
            Some(b'{') => self.object(),
            Some(b'[') => self.array(),
            Some(b'"') => self.string().map(Json::String),
            Some(b't') => self.literal("true", Json::Bool(true)),
            Some(b'f') => self.literal("false", Json::Bool(false)),
            Some(b'n') => self.literal("null", Json::Null),
            Some(b'-' | b'0'..=b'9') => self.number(),
            Some(_) => Err(format!("unexpected character at position {}", self.at)),
            None => Err("unexpected end of JSON input".to_owned()),
        }
    }

    fn number(&mut self) -> Result<Json, String> {
        let start = self.at;
        if self.peek() == Some(b'-') {
            self.at += 1;
        }
        let digits = |parser: &mut Parser<'_>| {
            let from = parser.at;
            while parser.peek().is_some_and(|byte| byte.is_ascii_digit()) {
                parser.at += 1;
            }
            parser.at > from
        };
        if self.peek() == Some(b'0') {
            self.at += 1;
        } else if !digits(self) {
            return Err(format!("bad number at position {start}"));
        }
        if self.peek() == Some(b'.') {
            self.at += 1;
            if !digits(self) {
                return Err(format!("bad number at position {start}"));
            }
        }
        if matches!(self.peek(), Some(b'e' | b'E')) {
            self.at += 1;
            if matches!(self.peek(), Some(b'+' | b'-')) {
                self.at += 1;
            }
            if !digits(self) {
                return Err(format!("bad number at position {start}"));
            }
        }
        let lexeme = std::str::from_utf8(&self.bytes[start..self.at]).map_err(|_| "bad number".to_owned())?;
        number_text(lexeme).map(Json::Number)
    }

    fn hex4(&mut self) -> Result<u32, String> {
        let digits = self.bytes.get(self.at..self.at + 4).ok_or_else(|| "bad escape at the end of the input".to_owned())?;
        let text = std::str::from_utf8(digits).map_err(|_| "bad \\u escape".to_owned())?;
        let value = u32::from_str_radix(text, 16).map_err(|_| format!("bad \\u escape at position {}", self.at))?;
        self.at += 4;
        Ok(value)
    }

    fn string(&mut self) -> Result<String, String> {
        self.expect(b'"')?;
        let mut out: Vec<u8> = Vec::new();
        loop {
            let byte = self.peek().ok_or_else(|| "unterminated string".to_owned())?;
            self.at += 1;
            match byte {
                b'"' => break,
                b'\\' => {
                    let escape = self.peek().ok_or_else(|| "unterminated string".to_owned())?;
                    self.at += 1;
                    match escape {
                        b'"' => out.push(b'"'),
                        b'\\' => out.push(b'\\'),
                        b'/' => out.push(b'/'),
                        b'b' => out.push(0x08),
                        b'f' => out.push(0x0c),
                        b'n' => out.push(b'\n'),
                        b'r' => out.push(b'\r'),
                        b't' => out.push(b'\t'),
                        b'u' => {
                            let mut unit = self.hex4()?;
                            if (0xD800..0xDC00).contains(&unit) && self.bytes.get(self.at..self.at + 2) == Some(b"\\u".as_slice()) {
                                self.at += 2;
                                let low = self.hex4()?;
                                if (0xDC00..0xE000).contains(&low) {
                                    unit = 0x10000 + ((unit - 0xD800) << 10) + (low - 0xDC00);
                                } else {
                                    return Err("a high surrogate is not followed by a low one".to_owned());
                                }
                            }
                            let ch = char::from_u32(unit).unwrap_or('\u{fffd}');
                            let mut buffer = [0u8; 4];
                            out.extend_from_slice(ch.encode_utf8(&mut buffer).as_bytes());
                        }
                        other => return Err(format!("bad escape \\{} at position {}", other as char, self.at - 1)),
                    }
                }
                0x00..=0x1f => return Err(format!("bad control character in a string at position {}", self.at - 1)),
                other => out.push(other),
            }
        }
        String::from_utf8(out).map_err(|_| "a string is not valid UTF-8".to_owned())
    }

    fn array(&mut self) -> Result<Json, String> {
        self.expect(b'[')?;
        let mut items = Vec::new();
        self.skip_space();
        if self.peek() == Some(b']') {
            self.at += 1;
            return Ok(Json::Array(items));
        }
        loop {
            self.skip_space();
            items.push(self.value()?);
            self.skip_space();
            match self.peek() {
                Some(b',') => self.at += 1,
                Some(b']') => {
                    self.at += 1;
                    return Ok(Json::Array(items));
                }
                _ => return Err(format!("expected ',' or ']' at position {}", self.at)),
            }
        }
    }

    fn object(&mut self) -> Result<Json, String> {
        self.expect(b'{')?;
        let mut entries: Vec<(String, Json)> = Vec::new();
        self.skip_space();
        if self.peek() == Some(b'}') {
            self.at += 1;
            return Ok(Json::Object(entries));
        }
        loop {
            self.skip_space();
            let name = self.string()?;
            self.skip_space();
            self.expect(b':')?;
            self.skip_space();
            let value = self.value()?;
            match entries.iter_mut().find(|(existing, _)| *existing == name) {
                Some(entry) => entry.1 = value,
                None => entries.push((name, value)),
            }
            self.skip_space();
            match self.peek() {
                Some(b',') => self.at += 1,
                Some(b'}') => {
                    self.at += 1;
                    return Ok(Json::Object(entries));
                }
                _ => return Err(format!("expected ',' or '}}' at position {}", self.at)),
            }
        }
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn objects_keep_the_order_they_were_written_in() {
        let text = r#"{"z": 1, "a": {"y": [1, 2, {"k": null}], "b": true}, "m": "x"}"#;
        let value = Json::parse(text).expect("parse");
        let expected = "{\n  \"z\": 1,\n  \"a\": {\n    \"y\": [\n      1,\n      2,\n      {\n        \"k\": null\n      }\n    ],\n    \"b\": true\n  },\n  \"m\": \"x\"\n}";
        assert_eq!(value.pretty(), expected);
        assert_eq!(Json::parse(&value.pretty()).expect("round trip"), value);
    }

    #[test]
    fn empty_containers_print_closed_and_numbers_print_as_javascript_prints_them() {
        let value = Json::parse(r#"{"a": {}, "b": [], "c": 1.0, "d": 1e3, "e": -0, "f": 0.5, "g": 30000}"#).expect("parse");
        assert_eq!(value.pretty(), "{\n  \"a\": {},\n  \"b\": [],\n  \"c\": 1,\n  \"d\": 1000,\n  \"e\": 0,\n  \"f\": 0.5,\n  \"g\": 30000\n}");
    }

    #[test]
    fn setting_a_key_replaces_it_in_place_or_appends_it() {
        let mut value = Json::parse(r#"{"a": 1, "b": 2}"#).expect("parse");
        value.set("a", Json::text("one")).expect("replace");
        value.set("c", Json::Bool(false)).expect("append");
        assert_eq!(value.pretty(), "{\n  \"a\": \"one\",\n  \"b\": 2,\n  \"c\": false\n}");
        assert!(Json::Null.set("a", Json::Null).is_err());
        assert_eq!(value.get("b"), Some(&Json::Number("2".to_owned())));
        assert!(value.get("missing").is_none());
    }

    #[test]
    fn a_duplicate_key_keeps_its_first_place_and_its_last_value() {
        let value = Json::parse(r#"{"a": 1, "b": 2, "a": 3}"#).expect("parse");
        assert_eq!(value.pretty(), "{\n  \"a\": 3,\n  \"b\": 2\n}");
    }

    #[test]
    fn strings_escape_the_way_json_stringify_escapes_them() {
        let value = Json::parse(r#"{"k": "line\nbreak \"q\" back\\slash \u0001 café 😀 /"}"#).expect("parse");
        let printed = value.pretty();
        assert!(printed.contains(r#""line\nbreak \"q\" back\\slash "#), "{printed}");
        assert!(printed.contains(&format!("\\u{:04x}", 1)), "{printed}");
        assert!(printed.contains("caf\u{e9} \u{1f600} /"), "{printed}");
    }

    #[test]
    fn malformed_input_is_an_error() {
        for text in ["", "{", "{\"a\":}", "[1,]", "{\"a\" 1}", "tru", "01x", "\"open", "{} x"] {
            assert!(Json::parse(text).is_err(), "{text:?} should not parse");
        }
    }
}
