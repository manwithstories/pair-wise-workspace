// mediad_compat.h bridges FFmpeg 9.1 enum/macro identifiers that the cgo
// constant parser cannot resolve. Each identifier is redefined to its exact
// integer value, so behavior is identical to including the upstream header
// directly. Values were read from the installed FFmpeg 9.1 headers.
#ifndef MEDIAD_ASTIAV_COMPAT_H
#define MEDIAD_ASTIAV_COMPAT_H

#include <libavcodec/avcodec.h>
#include <libavutil/frame.h>
#include <libswscale/swscale.h>

// libavcodec AVCodecID members that the cgo parser cannot track through the
// large auto-incrementing enum.
#ifndef MEDIAD_CODEC_ID_FIXUPS
#define MEDIAD_CODEC_ID_FIXUPS
#define AV_CODEC_ID_JPEGXL_ANIM   269
#define AV_CODEC_ID_PRORES_RAW    271
#define AV_CODEC_ID_IVTV_VBI      94234
#define AV_CODEC_ID_SMPTE_436M_ANC 98317
#endif

// libavutil frame flag expressed as a shift expression cgo cannot parse.
#ifndef AV_FRAME_FLAG_LOSSLESS_FIXUP
#define AV_FRAME_FLAG_LOSSLESS_FIXUP 1
#undef AV_FRAME_FLAG_LOSSLESS
#define AV_FRAME_FLAG_LOSSLESS 32
#endif

// libswscale flags expressed with shift expressions in the enum.
#ifndef SWS_STRICT_FIXUP
#define SWS_STRICT_FIXUP 1
#undef SWS_STRICT
#define SWS_STRICT 2048
#endif

#endif
