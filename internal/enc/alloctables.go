package enc

// halfTargetLong[r] and halfTargetShort[r] are the part of a band's noise target
// (alloc.go) that depends on the band alone, for the scalefactor bands of
// MPEG-1 rate r (0 = 44100, 1 = 48000, 2 = 32000): half of log2 of the band's lines per
// Bark and half of log2 of its lines. The Bark scale is Zwicker's
// 13 atan(0.00076 f) + 3.5 atan((f/7500)^2). The three windows of a short granule
// together have three times a window's lines to a Bark.
//
// They are literals because the formula needs math.Atan and math.Log2, whose
// results differ between architectures; TestHalfTargetTables compares them with it.
var halfTargetLong = [3][21]float64{
	{0x1.b4324f493c2bp+00, 0x1.b8b7aff4dc2eep+00, 0x1.c1b81e38c92bp+00, 0x1.ce85534caf57p+00, 0x1.de4b091152d0cp+00, 0x1.f0308b967df4ap+00,
		0x1.2996efd58f29cp+01, 0x1.38a3d63e5acd1p+01, 0x1.648528eda3c62p+01, 0x1.775f1722ba5e5p+01, 0x1.9f1f0af1c5cbp+01, 0x1.c43f1841e411ap+01,
		0x1.f3b9b75ab8cc2p+01, 0x1.0e4c87ccc5a7ap+02, 0x1.1f9146b2ee125p+02, 0x1.2eb184f4d59dap+02, 0x1.40ad8eb9a86d8p+02, 0x1.56a0540cde9d4p+02,
		0x1.6eb3070ac6da8p+02, 0x1.84421f7d0eecep+02, 0x1.a85721d6d5032p+02}, // 44100 Hz
	{0x1.a4af1051b618dp+00, 0x1.aa0ca48d41e1fp+00, 0x1.b49f984861c9bp+00, 0x1.c37cdadc7cc7ep+00, 0x1.d58edbd96f7cep+00, 0x1.e9c54829d9de6p+00,
		0x1.27b4fdffc4344p+01, 0x1.381e606cb7263p+01, 0x1.482046cdc505ap+01, 0x1.74213ec42df12p+01, 0x1.9ce47ea563d15p+01, 0x1.c2ac048b124cep+01,
		0x1.f248f8a7e4276p+01, 0x1.0817649a60f5p+02, 0x1.196df364f334ap+02, 0x1.2ca849a61c8dep+02, 0x1.3f9cd2f83cb78p+02, 0x1.546c5200e315fp+02,
		0x1.6b4f60943a2c9p+02, 0x1.8532483275ce3p+02, 0x1.976ad743a663fp+02}, // 48000 Hz
	{0x1.ef14c2a85e49ep+00, 0x1.f16b75188863cp+00, 0x1.f63cf3f01b80cp+00, 0x1.fd534014d3035p+00, 0x1.03336c9358334p+01, 0x1.089317768e96ap+01,
		0x1.35a77b09b5a9bp+01, 0x1.3fc2b131eada7p+01, 0x1.66d1cbba29e3ep+01, 0x1.8bc870f7fc9dep+01, 0x1.b00a76bb8ac86p+01, 0x1.e135ba66a9693p+01,
		0x1.075caac9237cap+02, 0x1.1bd2db2063426p+02, 0x1.30e0b0cb0151cp+02, 0x1.4537f304efcc6p+02, 0x1.571df5e49569ep+02, 0x1.6b4c99a96e1a4p+02,
		0x1.83637fcf41eaap+02, 0x1.a0661458d95a8p+02, 0x1.bf54342565828p+02}, // 32000 Hz
}

var halfTargetShort = [3][12]float64{
	{0x1.ba203a1b122cp+00, 0x1.de7d8317b26a2p+00, 0x1.0b5ef1b409dcdp+01, 0x1.291661d777772p+01, 0x1.6f4703545df24p+01, 0x1.ad8f1ba15563cp+01,
		0x1.e0b975cf770d6p+01, 0x1.048f96227f1fcp+02, 0x1.171669df1260bp+02, 0x1.32271cc719b84p+02, 0x1.505210540c248p+02, 0x1.780417dbd801ap+02}, // 44100 Hz
	{0x1.abaad87b6dd3ep+00, 0x1.d59ca7e707d1cp+00, 0x1.0a1c6f36a73fap+01, 0x1.29f214bce44dep+01, 0x1.71201fea99d7ep+01, 0x1.909d54e15183p+01,
		0x1.db2af039139b6p+01, 0x1.02511ca7fb5b9p+02, 0x1.15f15d9e45ba2p+02, 0x1.2c519b9708b1ap+02, 0x1.4b1b925013f5cp+02, 0x1.6f6ec1ade20dcp+02}, // 48000 Hz
	{0x1.f238ea786cb6p+00, 0x1.0363ffe580b43p+01, 0x1.1521ae2d67192p+01, 0x1.2a5a51e883c2ep+01, 0x1.6a8203d6b55a8p+01, 0x1.a6b3847dac302p+01,
		0x1.f0ede99426dc1p+01, 0x1.1666cdecfd6ebp+02, 0x1.2ddccb24b89ccp+02, 0x1.48f6225ec6ccfp+02, 0x1.6b7fdf6175e93p+02, 0x1.9104cd7e6ef3ep+02}, // 32000 Hz
}
