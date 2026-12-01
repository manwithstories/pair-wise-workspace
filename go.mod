module mediad

go 1.25.6

require github.com/asticode/go-astiav v0.43.0

require github.com/asticode/go-astikit v0.42.0 // indirect

// go-astiav v0.43.0 references cgo macros (e.g. AV_FRAME_FLAG_LOSSLESS,
// defined as `1 << 5`) that the cgo constant parser cannot resolve against
// FFmpeg 9.1 headers, and v0.42.0 fails on codec ids removed in 9.x. The
// local fork in thirdparty/ is byte-identical to v0.43.0 except that the
// handful of unresolvable macro references are replaced by their literal
// values, keeping the dependency pinned and fully offline-reproducible.
replace github.com/asticode/go-astiav => ./thirdparty/go-astiav
