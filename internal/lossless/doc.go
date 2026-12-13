// Package lossless keeps what SpectraNode saves to disk as small as it can
// be without losing a bit, and proves it: nothing is ever replaced until
// its compressed copy has been decoded again and compared with the
// original, byte for byte (or pixel for pixel, for images whose container
// changes).
//
// Formats, chosen from measurements on the station's own files:
//
//   - Audio (16-bit PCM WAV): FLAC -8, or seekable zstd of the whole WAV
//     when that is smaller. FLAC wins on speech and FM-satellite audio;
//     zstd wins on full-scale FM-discriminator noise (Doppler SSTV demods),
//     where the samples are clipped and FLAC's predictor finds nothing.
//     FLAC plays natively in every current browser; .wav.zst is served
//     decompressed as audio/wav, with Range, from its seek table.
//   - Raw 8-bit IQ: FLAC with I and Q as two unsigned 8-bit channels (it
//     beat zstd and xz at every level on real passes), seekable zstd when
//     flac isn't installed. RestoreIQ gives SatDump its .cu8 back.
//   - PNG products: lossless WebP when it is smaller and the PNG carries
//     nothing WebP can't (8-bit, no gamma/ICC/text chunks); otherwise the
//     PNG is re-packed in place by oxipng. Both are checked pixel by pixel.
//   - JPEG: jpegtran -optimize -copy all (a lossless Huffman re-pack; the
//     DCT coefficients and markers are untouched). Never transcoded.
//   - Map tiles: optimized in place, same format, same name, so Leaflet,
//     tar1090 and HTTP caching are unaffected.
//   - Text and binary stores: zstd (klauspost/compress, pure Go).
//
// Heavy work runs through a Migrator: one file at a time, nice 19 and
// idle I/O class, a duty cycle that leaves the CPU free most of the time,
// paused around satellite passes, resumable through a journal, and
// reporting progress for the console's Storage view.
package lossless
