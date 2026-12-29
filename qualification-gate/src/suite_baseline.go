package main

// Downward baseline ratchet of existing pre-migration Q1 findings across self-owned repositories (29 December 2026).
// Each key is sha256Hex("<repoSlug>|Q1 ...|<evidence>")[0:16], the evidence being the pins, commands and bytes behind it. Removing a retired pin or migrating journeys shrinks what can match;
// any new retired pin, route or broken journey has no digest here and fails immediately.
var suiteLegacyBaseline = map[string]bool{
	"00dbc45fbcc38a0d": true, "01252d1eff451db0": true, "012f78e163ddf3d6": true, "045a149f804e2f91": true, "049b0cb58d0136e3": true, "0570851e39943127": true,
	"05dd41aa2a399b98": true, "06e5d6161161f932": true, "08871074f0b55a89": true, "09d594d5c3e40c30": true, "0b414c8b0d1df910": true, "0b65afbcbe8fcca3": true,
	"0ef997d18472bca1": true, "1023ef7419cc963d": true, "1062b897e739c3a5": true, "1083672f7eb023fb": true, "114756d1ded3ccdf": true, "11c4671100fba1ab": true,
	"11f85a4cf45a25f2": true, "1546c9cbc02a1208": true, "1850bee7ea660777": true, "187f68ffa0bf3060": true, "1a1f93cf647207b8": true, "1b73078cd6954771": true,
	"1c02f7ad62cfc106": true, "1ce2cdd6db95a2cf": true, "202b574a1e901c88": true, "263a935831515cf5": true, "2893a637a183c710": true, "2d98be3a8f8c7966": true,
	"2e3ecb2e36b811d9": true, "2e4c3ec97b3db464": true, "2fc577201a08ed04": true, "3158a52363bc63ea": true, "321f662411bfdbc7": true, "34094c24f51f7a2e": true,
	"3499e1c8b580c17b": true, "35a983a2714b81fb": true, "3aff5c4ab15be94f": true, "3b220f8e690cda89": true, "3feee4a0f5e3cee4": true, "40f1efb8428803dc": true,
	"41256f45ab55efa2": true, "42c336605e0724f4": true, "43307994ad8dceaf": true, "446317983a952fd6": true, "4465729cb0cec56b": true, "46b7ade8b759b77d": true,
	"49029b96e9b529a4": true, "4b38fafe0c64e5cf": true, "4b8b4b1f922f592b": true, "4baef8616d27c646": true, "4f5e104092e17194": true, "53261d659ebf4d3d": true,
	"578f33f1fa77fd2c": true, "5797b1e34354d50e": true, "5935aa5d64a05cb1": true, "5a36d6a481297c67": true, "5c68e97b409bd04a": true, "5dfed70db0ccc1d4": true,
	"5e9ca1f2713a0186": true, "5feb4f9e2af3c3f8": true, "621bbfa039b4c283": true, "629f347bb1d4efa2": true, "62e14ab466e9deb4": true, "6691648d86c26398": true,
	"682a2174c0865ab1": true, "684055d171aa089d": true, "6ab886c1d10717a3": true, "6ee2e33c44a44985": true, "6f8217a4b14b1639": true, "738e625a1d758000": true,
	"745b26b806cca4c4": true, "76850b027ddd2662": true, "78292940339465ef": true, "78f1c5b591829e1f": true, "7a5275e3319ec264": true, "7ae4f5ae0474fe82": true,
	"7ceb630789fdafb6": true, "7d53a81afcf44049": true, "7d9321dc8c4cb119": true, "7daca84f7c1e16d0": true, "7f01b9dfc66b1502": true, "80bfdd4507e64a27": true,
	"81a0655638196c2c": true, "84102160b6787e1c": true, "8492c9c9c83de3f5": true, "854e13afdbde1fcc": true, "86869040ef612aa3": true, "86fc3a87cbc1a2ad": true,
	"8aea5a435953a7ed": true, "8bec5c5d54099be7": true, "8c91088052fba540": true, "8d13d28cc521d77d": true, "8f36d084d1efc7d5": true, "903f5a1fa6dd0706": true,
	"9079f5064f2ebe59": true, "934c6b90fe320283": true, "99514e762b729ec1": true, "9d95629f1a46b168": true, "a1aac40677ea87bf": true, "a2631845cf4f219c": true,
	"a5857983fa2af520": true, "a80dde521f2f5f9e": true, "a859a105b8e63c16": true, "a958b05f9b10a6ca": true, "a9e2529b264af26e": true, "ab7f089d85e2583b": true,
	"ad9adfa7b4a27a96": true, "aec7d462c1a9f97c": true, "af5ac71d525bca0a": true, "b09237bf8ad70419": true, "b122e3ff47d986ba": true, "b49dab47b3980016": true,
	"b4b99034ef82bf9d": true, "b66a9a2127c79629": true, "bc54a83d8c49777c": true, "bcca597b6161e29c": true, "bdaa6079f341cb82": true, "be195b512f72fce5": true,
	"c01c690594b04aef": true, "c3706037eefced6c": true, "c4435b9f39b51b19": true, "c4ec93dcfa1a2a5d": true, "c6832411767bb1c8": true, "c761af0cb0fc6256": true,
	"c7b9a7592036eb3a": true, "c85d3960e4b8f4de": true, "ca61d84cc83ac35d": true, "ca9fe566fe0df6d2": true, "cd880be05567262f": true, "cf26648cfba3b374": true,
	"d0471048702f9da6": true, "d148b78db310bb16": true, "d414db4b3dae5c26": true, "d50bf7fb873bafe4": true, "d56fa0d9e53ded36": true, "d5f77323457cd34c": true,
	"d8008e7903d35f96": true, "d9f0f0866571b5a3": true, "de978c0b0e858341": true, "dffaf9a40d755d80": true, "e1cd5a35b8df3a2e": true, "e465d11276f52a13": true,
	"e50e2f3ea4273da5": true, "e521b4ea76a6b387": true, "e93602875d14cdfd": true, "eb4259a86ccd358a": true, "eb93ce73abebdeeb": true, "ee33c3fc35aad0dc": true,
	"f126f59c46b25bf9": true, "f25d997059edfcd2": true, "f366edd835e9ffa2": true, "f4860ea15da55c71": true, "f5972530ec6506f6": true, "f67d1c502d83270f": true,
	"f7488226095dfe9a": true, "fc7c848540ac9a94": true, "fe9f612db6d72094": true,
}
