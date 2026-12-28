// fakechip - stands in for the car's Intel libraries where there is no such chip: libmfxhw64.so, libva.so.1,
// libva-drm.so.1 and the VP9 plug-in in one file. It decodes with FFmpeg's libavcodec and is strict about how it is
// asked. What it cannot show is how the real chip behaves. Built by native/tubed/chip_test.go.
//   KK_FAKE=init | plugin | partial | device | error:N | crash:N | hang:N | green | slow:MS | print   goes wrong at picture N
#include <libavcodec/avcodec.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

#include "mfxplugin.h"
#include "mfxvideo.h"

#define MUST(x)                                                                                                       \
    do                                                                                                                \
        if (!(x)) {                                                                                                   \
            fprintf(stderr, "fakechip: wrong: %s (line %d)\n", #x, __LINE__);                                         \
            _exit(99);                                                                                                \
        }                                                                                                             \
    while (0)

static int is(const char *what)
{
    const char *e = getenv("KK_FAKE");
    size_t n = strlen(what);
    if (!e || strncmp(e, what, n) || (e[n] && e[n] != ':'))
        return 0;
    return e[n] ? atoi(e + n + 1) : 1;
}

static int handle, inited, vp9, decoding, scaling, shown;
static mfxFrameSurface1 **pool;
static int pool_n;
static AVCodecContext *cc;
static struct { mfxFrameSurface1 *s; AVFrame *f; } held[64];

void *vaGetDisplayDRM(int fd) { MUST(fd >= 0); return &handle; }
int vaInitialize(void *d, int *a, int *b) { MUST(d == &handle); *a = 0, *b = 99; return is("device"); }

mfxStatus MFXInitEx(mfxInitParam p, mfxSession *s)
{
    MUST(p.Implementation == (MFX_IMPL_HARDWARE | MFX_IMPL_VIA_VAAPI) && p.Version.Major == 1 && p.Version.Minor <= 24);
    if (is("print"))
        printf("a driver that says something here\n"), fflush(stdout);
    if (is("init") || is("old"))
        return MFX_ERR_UNSUPPORTED;
    inited = 1;
    *s = (mfxSession)&inited;
    return MFX_ERR_NONE;
}
mfxStatus MFXInit(mfxIMPL i, mfxVersion *v, mfxSession *s)
{
    MUST(i == (MFX_IMPL_HARDWARE | MFX_IMPL_VIA_VAAPI) && v->Major == 1);
    inited = 1, *s = (mfxSession)&inited;
    return is("init") ? MFX_ERR_UNSUPPORTED : 0;
}
mfxStatus MFXVideoCORE_SetHandle(mfxSession s, mfxHandleType t, mfxHDL h)
{
    MUST(s && inited && t == MFX_HANDLE_VA_DISPLAY && h == &handle);
    return MFX_ERR_NONE;
}
static mfxStatus param(mfxHDL h, mfxPluginParam *p) { (void)h; p->Type = MFX_PLUGINTYPE_VIDEO_DECODE; p->CodecId = MFX_CODEC_VP9; return 0; }
mfxStatus CreatePlugin(mfxPluginUID u, mfxPlugin *p)
{
    MUST(!memcmp(&u, &MFX_PLUGINID_VP9D_HW, sizeof u));
    p->GetPluginParam = param;
    return is("plugin") ? MFX_ERR_UNSUPPORTED : 0;
}
mfxStatus MFXVideoUSER_Register(mfxSession s, mfxU32 t, const mfxPlugin *p) { MUST(s && t == MFX_PLUGINTYPE_VIDEO_DECODE && p->GetPluginParam); vp9 = 1; return 0; }

static AVFrame *next(void)
{
    AVFrame *f = av_frame_alloc();
    if (!avcodec_receive_frame(cc, f))
        return f;
    av_frame_free(&f);
    return NULL;
}
static void start(void)
{
    cc = avcodec_alloc_context3(avcodec_find_decoder(vp9 ? AV_CODEC_ID_VP9 : AV_CODEC_ID_H264));
    cc->thread_count = 3;
    MUST(!avcodec_open2(cc, NULL, NULL));
}
static void give(const mfxBitstream *b)
{
    AVPacket *p = av_packet_alloc();
    MUST(!av_new_packet(p, b->DataLength));
    memcpy(p->data, b->Data + b->DataOffset, b->DataLength);
    p->pts = b->TimeStamp;
    avcodec_send_packet(cc, p);
    av_packet_free(&p);
}
mfxStatus MFXVideoDECODE_DecodeHeader(mfxSession s, mfxBitstream *b, mfxVideoParam *p)
{
    MUST(s && b->DataLength && p->mfx.CodecId == (vp9 ? MFX_CODEC_VP9 : MFX_CODEC_AVC));
    if (!vp9)
        MUST(!memcmp(b->Data, "\0\0\0\1", 4) || !memcmp(b->Data, "\0\0\1", 3)); // not as it lies in an MP4
    start();
    give(b);
    avcodec_send_packet(cc, NULL);
    AVFrame *f = next();
    if (!f)
        return MFX_ERR_MORE_DATA;
    mfxFrameInfo *i = &p->mfx.FrameInfo;
    i->FourCC = f->format == AV_PIX_FMT_YUV420P ? MFX_FOURCC_NV12 : MFX_FOURCC_P010;
    i->ChromaFormat = MFX_CHROMAFORMAT_YUV420;
    i->CropW = f->width, i->CropH = f->height, i->Width = (f->width + 15) & ~15, i->Height = (f->height + 15) & ~15;
    i->PicStruct = MFX_PICSTRUCT_PROGRESSIVE;
    avcodec_free_context(&cc);
    return MFX_ERR_NONE;
}
mfxStatus MFXVideoDECODE_QueryIOSurf(mfxSession s, mfxVideoParam *p, mfxFrameAllocRequest *r)
{
    MUST(s && p->IOPattern == MFX_IOPATTERN_OUT_OPAQUE_MEMORY && p->AsyncDepth);
    r->NumFrameSuggested = 6, r->Type = 0x1234;
    return 0;
}
mfxStatus MFXVideoVPP_QueryIOSurf(mfxSession s, mfxVideoParam *p, mfxFrameAllocRequest r[2])
{
    MUST(s && p->IOPattern == (MFX_IOPATTERN_IN_OPAQUE_MEMORY | MFX_IOPATTERN_OUT_SYSTEM_MEMORY));
    r[0].NumFrameSuggested = 2;
    return 0;
}
static const mfxExtOpaqueSurfaceAlloc *opaque(const mfxVideoParam *p)
{
    MUST(p->NumExtParam == 1 && p->ExtParam[0]->BufferId == MFX_EXTBUFF_OPAQUE_SURFACE_ALLOCATION && p->ExtParam[0]->BufferSz == sizeof(mfxExtOpaqueSurfaceAlloc));
    return (const mfxExtOpaqueSurfaceAlloc *)p->ExtParam[0];
}
mfxStatus MFXVideoDECODE_Init(mfxSession s, mfxVideoParam *p)
{
    const mfxExtOpaqueSurfaceAlloc *o = opaque(p);
    MUST(s && !decoding && !p->mfx.DecodedOrder && o->Out.NumSurface == 8 && o->Out.Type == 0x1234);
    pool = o->Out.Surfaces, pool_n = o->Out.NumSurface, decoding = 1;
    for (int i = 0; i < pool_n; i++)
        MUST(!pool[i]->Data.Y && pool[i]->Info.Width == p->mfx.FrameInfo.Width);
    start();
    return is("partial") ? MFX_WRN_PARTIAL_ACCELERATION : 0;
}
mfxStatus MFXVideoVPP_Init(mfxSession s, mfxVideoParam *p)
{
    const mfxExtOpaqueSurfaceAlloc *o = opaque(p);
    const mfxFrameInfo *a = &p->vpp.In, *b = &p->vpp.Out;
    MUST(s && decoding && !scaling && o->In.Surfaces == pool && o->In.NumSurface == pool_n && o->In.Type == 0x1234);
    MUST(a->FrameRateExtN && a->FrameRateExtD && a->FrameRateExtN == b->FrameRateExtN && a->FrameRateExtD == b->FrameRateExtD);
    MUST(b->FourCC == MFX_FOURCC_NV12 && b->Width % 16 == 0 && b->Height % 16 == 0 && b->CropW && b->CropW <= b->Width && b->CropH <= b->Height);
    scaling = 1;
    return 0;
}
mfxStatus MFXVideoDECODE_DecodeFrameAsync(mfxSession s, mfxBitstream *b, mfxFrameSurface1 *work, mfxFrameSurface1 **out, mfxSyncPoint *sp)
{
    static int drained, turn;
    MUST(s && decoding && work && !work->Data.Locked && !drained + !b);
    if (++turn % 7 == 0)
        return MFX_WRN_DEVICE_BUSY;
    if (b && b->DataLength) {
        MUST(b->DataFlag == MFX_BITSTREAM_COMPLETE_FRAME && b->DataOffset + b->DataLength <= b->MaxLength);
        give(b);
        b->DataOffset += b->DataLength, b->DataLength = 0;
    } else if (!b && !drained)
        drained = 1, avcodec_send_packet(cc, NULL);
    AVFrame *f = next();
    if (!f)
        return MFX_ERR_MORE_DATA;
    shown++;
    if (is("error") && shown >= is("error"))
        return MFX_ERR_DEVICE_FAILED;
    if (is("crash") && shown >= is("crash"))
        *(volatile int *)0 = 1;
    while (is("hang") && shown >= is("hang"))
        pause();
    if (is("slow"))
        usleep(is("slow") * 1000);
    for (int i = 0; i < 64; i++)
        if (!held[i].s) {
            held[i].s = work, held[i].f = f;
            break;
        }
    work->Data.Locked = 1;
    work->Info.CropW = work->Info.CropH = 0; // as a plug-in may leave it
    work->Data.TimeStamp = f->pts;
    *out = work, *sp = (mfxSyncPoint)work;
    return 0;
}
static void drop(mfxFrameSurface1 *s)
{
    for (int i = 0; i < 64; i++)
        if (held[i].s == s)
            av_frame_free(&held[i].f), held[i].s = NULL, s->Data.Locked = 0;
}
mfxStatus MFXVideoVPP_RunFrameVPPAsync(mfxSession s, mfxFrameSurface1 *in, mfxFrameSurface1 *out, mfxExtVppAuxData *aux, mfxSyncPoint *sp)
{
    AVFrame *f = NULL;
    for (int i = 0; i < 64; i++)
        if (held[i].s == in)
            f = held[i].f;
    MUST(s && scaling && f && in->Info.CropW == f->width && in->Info.CropH == f->height && !aux && out->Data.Y && out->Data.Pitch >= out->Info.CropW);
    MUST(out->Data.UV == out->Data.Y + out->Data.Pitch * out->Info.Height); // together, or the chip does not copy it itself
    int w = out->Info.CropW, h = out->Info.CropH;
    int same = w == f->width && h == f->height && !is("green");
    for (int y = 0; same && y < h; y++) {
        memcpy(out->Data.Y + y * out->Data.Pitch, f->data[0] + y * f->linesize[0], w);
        for (int x = 0; y < h / 2 && x < w / 2; x++)
            for (int k = 0; k < 2; k++)
                out->Data.UV[y * out->Data.Pitch + 2 * x + k] = f->data[1 + k][y * f->linesize[1 + k] + x];
    }
    for (int y = 0; !same && y < h; y++)
        for (int x = 0; x < w; x++) {
            int a = (2 * x + 1) * f->width / (2 * w), b = (2 * y + 1) * f->height / (2 * h);
            out->Data.Y[y * out->Data.Pitch + x] = is("green") ? 0 : f->data[0][b * f->linesize[0] + a];
            if (y < h / 2 && x < w / 2)
                for (int k = 0; k < 2; k++)
                    out->Data.UV[y * out->Data.Pitch + 2 * x + k] = is("green") ? 0 : f->data[1 + k][b * f->linesize[1 + k] + a];
        }
    *sp = (mfxSyncPoint)in;
    return 0;
}
mfxStatus MFXVideoCORE_SyncOperation(mfxSession s, mfxSyncPoint sp, mfxU32 ms) { MUST(s && sp && ms); drop((mfxFrameSurface1 *)sp); return 0; }
