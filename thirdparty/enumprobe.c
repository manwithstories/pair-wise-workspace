#include <stdio.h>
#include <libavcodec/codec_id.h>
int main() {
    printf("IVTV_VBI=%d\n", AV_CODEC_ID_IVTV_VBI);
    printf("JPEGXL_ANIM=%d\n", AV_CODEC_ID_JPEGXL_ANIM);
    printf("PRORES_RAW=%d\n", AV_CODEC_ID_PRORES_RAW);
    printf("SMPTE_436M_ANC=%d\n", AV_CODEC_ID_SMPTE_436M_ANC);
    printf("FIRST=%d LAST=%d\n", AV_CODEC_ID_FIRST_AUDIO, AV_CODEC_ID_WRAPPED_AVFRAME);
    return 0;
}
