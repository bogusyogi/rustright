package main

// Downward baseline ratchet of existing pre-migration Q1 findings across self-owned repositories (29 December 2026).
// Each key is sha256Hex("<repoSlug>|Q1 ...")[0:16]. Removing a retired pin or migrating journeys shrinks what can match;
// any new retired pin, route or broken journey has no digest here and fails immediately.
var suiteLegacyBaseline = map[string]bool{
	"f0f8037c682fbae1": true, "6ac82d610a3bb10f": true, "b2b9f42d568d8bcc": true, "aff2209167a64acf": true, "737dcf6ac26dd54a": true, "21a85e9b93ac45f4": true,
	"0b2647f1a30ae636": true, "e5d73df2b8ad650b": true, "e8cfd1d7a4a854d4": true, "c8a7fec2b3f3edf4": true, "6215ca3d4fddbcb8": true, "04b9c25e23d96363": true,
	"08e8c8907c0b4e43": true, "c703eea5d5287208": true, "3a16f13aa9db24a1": true, "fa177371c992ead0": true, "4988b67c8d26f91a": true, "448806eeba02ed59": true,
	"7d65e02018f4457b": true, "013ca37d0b47dd70": true, "b0b92cb8f83da774": true, "e996f2e69d014bf4": true, "4a364ea5849ca24a": true, "1f42f1ea16818876": true, "a4505686893edcdd": true,
	"2913068d1f267a18": true, "7fb1e1a3c26ec8c1": true, "d304ad0206c94a46": true, "1bb577252281417a": true, "02139bf9666e345e": true, "10e38c559f3cc867": true,
	"e68d0950ce7a09f0": true, "fd0f79896419c641": true, "6b0368034b75eb53": true, "7939352e5121c8b2": true, "4a7b6db0a1db1458": true, "805f4491e9d4c3ad": true,
	"6ea71111a06cad5d": true, "0d03e37fa9657404": true, "6fb334d60b4b8139": true, "5d96a9c6902350be": true, "9d8eb223428a9498": true, "4bcaa7a755261c50": true,
	"4f26453fa09a16fc": true, "9ee6a9fc9830633b": true, "14dd59b3ab69c493": true, "db8d192f41e05e16": true, "5a047a8cc837ace7": true, "2f1d35c61be6f164": true,
	"76552ac0bec328c5": true, "d371e194e40e9fb6": true, "37f76d33b3846d88": true, "f275f9c451b958f5": true, "74750c5ee6f2c314": true, "fe5f8e9506277d06": true,
	"9d2bfae0dd16a0a4": true, "3658c1a6853a16c9": true, "c1b263e70092d8fe": true, "2b19b53788fae732": true, "8629d61b7cb4e666": true, "2aa934a39c945c58": true,
	"9b0bfe1d153301b2": true, "084aa6f297291c3b": true, "7f3c9c82775909db": true, "5930bcdd9a9b2ea0": true, "fe82fdfaf5a87e59": true, "413f3758929d556e": true,
	"9c11b0f41ccef7fb": true, "00a066c8ef094c48": true, "725df38ea75a3642": true, "ea67bc299c7fbc94": true, "dca2f07ff07d40b9": true, "3c72a98b028cb7eb": true,
	"011b90951f0ce825": true, "02b54e556de35e8c": true, "eff1c43287bccbe2": true, "c8a34cff2c6a1463": true, "0e8b065bec5cbf65": true, "227a638893edf22a": true,
	"8dfb238d79f998e7": true, "5ed0866f04993107": true, "d6e49f38627fee7f": true, "45db14a7d5e491bf": true, "0bd7b89f11d149fd": true, "d45bde617094e833": true,
	"f925b89cf5b6407e": true, "88c3fbf24d82e4e8": true, "0db77cbfacaea24f": true, "f4730a49be959caa": true, "737f8e0dd0593304": true, "0a8e4b5a66725d03": true,
	"3632617681c59d08": true, "12e407ed8e6baaed": true, "3adc4e828ffb63d9": true, "09c6b86c58888e08": true, "483dcd01c3a50326": true, "77ee88561b29ac10": true,
	"4f934867f1de5bf8": true, "afbe1310fb4cdcce": true, "6fee296d19281fab": true, "60f2238df1db6584": true, "8d0793fce1805cc3": true, "fad46b3f36b9f6d4": true,
	"28a8a4494fffcb70": true, "9cb560460b544c04": true, "0de4f4e66a2ab2b4": true, "d7be79f64bb1bf75": true, "49cb2a1a33b11d7d": true, "1667c92479085362": true,
	"157b5fa32513ca16": true, "f3a8539ac27fc797": true, "26360cab92120e33": true, "873486a13ee57562": true, "4b07f62bfe1c2682": true, "ba56cc694a3c88c9": true,
	"4d1a304ab5fd2c0e": true, "4cd99d1d3d8841d6": true, "02221c1e38317fca": true, "88c0f74210d5a471": true, "f880a9ca96b8473a": true, "a7d09dd5d4608da2": true,
	"dd51bb2f6d8a27dd": true, "01eea422b042be59": true, "004a55f31e9de4fd": true, "de761ef8d898517c": true, "698dc2358d36d77d": true, "31fdd559281ed49b": true,
	"d35e117d7048040f": true, "d6112bcaee147347": true, "ba6e8fb08174fc02": true, "42912b52550acf84": true, "68338b0e9b4a4a95": true, "cd0a6a658c2b970f": true,
	"d802824e16b0d7a3": true, "e7576a86981b99bb": true, "610d0dc0f1244969": true, "0421ac6fc93ba483": true, "895d141bf94783a0": true, "463a424fde41c93b": true,
	"afc016f6e7f358ab": true, "37ade5bd26b1d95c": true, "7780d6db504d44fc": true, "4b076d2e3d65fcc8": true, "73dfc2c6b5359e4a": true, "1b4790d54758c03a": true,
	"7f9f672ed849e1f5": true, "66916c1d62bbdc33": true, "476b3b47384829fe": true, "be22695dc6adf4a4": true, "e77073304f03cea9": true, "2234ef3496a1d0d6": true,
	"01e4a67058bf6032": true, "1c996f013ad90f71": true, "c319d9e1d58df14b": true, "1a48aac78a5ecc69": true, "426f6c601bbffd24": true, "fb32745805475d0c": true,
	"e57803aae2ef54c9": true, "26a1ea70897a3559": true, "0b0fb91b3f2a3c05": true, "2deea0f6130cbe3b": true, "2c1fb78413b77715": true, "76c7167d93116088": true,
	"419a3a230a3088cc": true, "9d93645c3bebd214": true, "3e635c9fd4d6ec91": true, "cb20ea036a36248f": true, "02ff57f513bcc28c": true, "436b4dd87b609fac": true,
	"dea138b73ad20a17": true, "ebfce4887ff4c6c0": true, "4e5a61808c009185": true, "eaf43aca2ba25f1c": true, "f77f754e7509fbc7": true, "7a49c3e3668d75b8": true,
	"83c74ee5adda1f78": true, "4fb0db4d546712fb": true, "2028aee5420d6bb2": true,
}
