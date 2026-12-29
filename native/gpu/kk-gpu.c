// kk-gpu - decodes a video on the head unit's graphics chip (Intel, both iDrive 7 and iDrive 8), through the car's own
// Intel Media SDK. It does what kk-ffmpeg does for native/tubed/picture.go, so that either can stand in for the other:
//
//   kk-gpu FROM FPS WxH URL
//
// writes I420 pictures of that size to stdout, one every 1/FPS s from second FROM on. Reading the file is FFmpeg's
// (libavformat, linked in). The car's libraries are opened while it runs: where one is missing it says so and ends.
//
// Ends with 0: the video's end. 3: not on this chip (a line on stderr says why). 4: the file could not be read.
// Anything else: it crashed. native/tubed/chip.go goes on with kk-ffmpeg after all but 0 and 4.
#include <dlfcn.h>
#include <errno.h>
#include <fcntl.h>
#include <math.h>
#include <signal.h>
#include <stdarg.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/prctl.h>
#include <sys/resource.h>
#include <unistd.h>

#include <libavcodec/avcodec.h>
#include <libavcodec/bsf.h>
#include <libavformat/avformat.h>

#include "mfxplugin.h"
#include "mfxvideo.h"

enum { NOT_HERE = 3, UNREAD = 4, CRASHED = 70 };

static _Noreturn void end(int code, const char *f, ...)
{
    va_list a;
    va_start(a, f);
    fputs("graphics chip: ", stderr);
    vfprintf(stderr, f, a);
    fputc('\n', stderr);
    va_end(a);
    _exit(code); // the driver frees what a process had; its own clean-up can hang
}

/* ---------------- the car's libraries ---------------- */

#define CALLS(X)                                                                                                      \
    X(MFXInitEx) X(MFXVideoCORE_SetHandle) X(MFXVideoCORE_SyncOperation) X(MFXVideoUSER_Register)                     \
    X(MFXVideoDECODE_DecodeHeader) X(MFXVideoDECODE_QueryIOSurf) X(MFXVideoDECODE_Init)                               \
    X(MFXVideoDECODE_DecodeFrameAsync) X(MFXVideoVPP_QueryIOSurf) X(MFXVideoVPP_Init) X(MFXVideoVPP_RunFrameVPPAsync)
#define X(n) static __typeof__(n) *p_##n;
CALLS(X)
#undef X

static void *library(const char *name)
{
    char path[128];
    void *l = dlopen(name, RTLD_NOW | RTLD_GLOBAL);
    if (!l) {
        snprintf(path, sizeof path, "/usr/lib/%s", name);
        l = dlopen(path, RTLD_NOW | RTLD_GLOBAL);
    }
    if (!l)
        end(NOT_HERE, "%s", dlerror());
    return l;
}
static void *call(void *l, const char *name)
{
    void *f = dlsym(l, name);
    if (!f)
        end(NOT_HERE, "no %s in the car's library", name);
    return f;
}
static void ok(const char *what, mfxStatus s) // warnings are above 0
{
    if (s < 0)
        end(NOT_HERE, "%s: error %d", what, s);
}

/* ---------------- the chip ---------------- */

static mfxSession session;
static mfxVideoParam dec, vpp;
static mfxFrameSurface1 *pool, **pool_at, out;
static int pool_n;

static void open_chip(int vp9)
{
    void *l = library("libmfxhw64.so"), *va = library("libva.so.1"), *drm = library("libva-drm.so.1");
#define X(n) p_##n = (__typeof__(p_##n))call(l, #n);
    CALLS(X)
#undef X
    void *(*display)(int) = (void *(*)(int))call(drm, "vaGetDisplayDRM");
    int (*initialize)(void *, int *, int *) = (int (*)(void *, int *, int *))call(va, "vaInitialize");

    const char *node = getenv("KK_GPU_NODE");
    if (!node)
        node = "/dev/dri/renderD128";
    int fd = open(node, O_RDWR | O_CLOEXEC), major, minor, no;
    if (fd < 0)
        end(NOT_HERE, "%s: %s", node, strerror(errno));
    void *d = display(fd);
    if (!d)
        end(NOT_HERE, "no display for %s", node);
    if ((no = initialize(d, &major, &minor)))
        end(NOT_HERE, "vaInitialize: error %d", no);

    // GPUCopy: the chip itself copies the finished picture to memory; read by the processor that is most of the work
    mfxInitParam ip = {.Implementation = MFX_IMPL_HARDWARE | MFX_IMPL_VIA_VAAPI, .Version = {{.Major = 1, .Minor = 19}}, .GPUCopy = MFX_GPUCOPY_ON};
    mfxStatus s = p_MFXInitEx(ip, &session);
    if (s < 0) { // the older way in, without that
        __typeof__(MFXInit) *init = (__typeof__(init))dlsym(l, "MFXInit");
        if (!init || init(ip.Implementation, &ip.Version, &session) < 0)
            end(NOT_HERE, "MFXInitEx: error %d", s);
    }
    ok("SetHandle", p_MFXVideoCORE_SetHandle(session, MFX_HANDLE_VA_DISPLAY, d));
    if (!vp9)
        return;
    // this version of the SDK has VP9 in a plug-in
    static mfxPlugin plugin;
    mfxPluginParam pp = {0};
    const char *file = getenv("KK_GPU_VP9");
    void *pl = library(file ? file : "mediasdk/libmfx_vp9d_hw64.so");
    mfxStatus (*create)(mfxPluginUID, mfxPlugin *) = (mfxStatus(*)(mfxPluginUID, mfxPlugin *))call(pl, "CreatePlugin");
    ok("VP9 plug-in", create(MFX_PLUGINID_VP9D_HW, &plugin));
    ok("VP9 plug-in's kind", plugin.GetPluginParam(plugin.pthis, &pp));
    ok("VP9 plug-in's entry", p_MFXVideoUSER_Register(session, pp.Type, &plugin));
}

static mfxBitstream bits(const AVPacket *p, double t)
{
    // whole pictures only: the decoder need not wait for the next one to know this one is complete. Times are 90 kHz
    // and unsigned: ten seconds of room for what lies before 0
    return (mfxBitstream){.Data = p->data, .DataLength = p->size, .MaxLength = p->size, .DataFlag = MFX_BITSTREAM_COMPLETE_FRAME,
                          .TimeStamp = (mfxU64)llrint(fmax(0, t + 10) * 90000)};
}

// begin sets up decoding and scaling from the first key picture; false: its headers are not in this one
static int begin(const AVPacket *p, int vp9, int w, int h)
{
    static mfxExtOpaqueSurfaceAlloc od, ov;
    static mfxExtBuffer *ed[] = {&od.Header}, *ev[] = {&ov.Header};
    mfxFrameAllocRequest rd = {0}, rv[2] = {{0}};
    mfxBitstream b = bits(p, 0);
    dec.mfx.CodecId = vp9 ? MFX_CODEC_VP9 : MFX_CODEC_AVC;
    mfxStatus s = p_MFXVideoDECODE_DecodeHeader(session, &b, &dec);
    if (s == MFX_ERR_MORE_DATA)
        return 0;
    ok("DecodeHeader", s);
    mfxFrameInfo *in = &dec.mfx.FrameInfo;
    if (in->FourCC != MFX_FOURCC_NV12 || in->ChromaFormat != MFX_CHROMAFORMAT_YUV420)
        end(NOT_HERE, "not 8 bit 4:2:0");
    if (!in->CropW || !in->CropH)
        in->CropW = in->Width, in->CropH = in->Height;
    if (!in->FrameRateExtN || !in->FrameRateExtD) // the scaler wants one; it is the same in and out
        in->FrameRateExtN = 30, in->FrameRateExtD = 1;
    dec.AsyncDepth = vpp.AsyncDepth = 1;
    dec.IOPattern = MFX_IOPATTERN_OUT_OPAQUE_MEMORY;
    vpp.IOPattern = MFX_IOPATTERN_IN_OPAQUE_MEMORY | MFX_IOPATTERN_OUT_SYSTEM_MEMORY;
    vpp.vpp.In = vpp.vpp.Out = *in;
    mfxFrameInfo *o = &vpp.vpp.Out;
    o->PicStruct = MFX_PICSTRUCT_PROGRESSIVE;
    o->AspectRatioW = o->AspectRatioH = 1;
    o->Width = (w + 15) & ~15, o->Height = (h + 15) & ~15;
    o->CropX = o->CropY = 0, o->CropW = w, o->CropH = h;

    // the pictures stay in the chip's memory from the decoder to the scaler
    ok("decoder's memory", p_MFXVideoDECODE_QueryIOSurf(session, &dec, &rd));
    ok("scaler's memory", p_MFXVideoVPP_QueryIOSurf(session, &vpp, rv));
    pool_n = rd.NumFrameSuggested + rv[0].NumFrameSuggested;
    pool = calloc(pool_n, sizeof *pool);
    pool_at = calloc(pool_n, sizeof *pool_at);
    size_t pitch = o->Width, luma = pitch * o->Height;
    void *m;
    if (!pool || !pool_at || posix_memalign(&m, 4096, luma * 3 / 2))
        end(NOT_HERE, "no memory");
    for (int i = 0; i < pool_n; i++)
        pool[i].Info = *in, pool_at[i] = &pool[i];
    od.Header.BufferId = ov.Header.BufferId = MFX_EXTBUFF_OPAQUE_SURFACE_ALLOCATION;
    od.Header.BufferSz = ov.Header.BufferSz = sizeof od;
    od.Out.Surfaces = pool_at, od.Out.NumSurface = pool_n, od.Out.Type = rd.Type;
    ov.In = od.Out;
    dec.ExtParam = ed, vpp.ExtParam = ev;
    dec.NumExtParam = vpp.NumExtParam = 1;
    s = p_MFXVideoDECODE_Init(session, &dec);
    if (s == MFX_WRN_PARTIAL_ACCELERATION)
        end(NOT_HERE, "it would decode this on the processor");
    ok("decoder", s);
    ok("scaler", p_MFXVideoVPP_Init(session, &vpp));
    out.Info = *o;
    out.Data.Y = m, out.Data.UV = out.Data.Y + luma, out.Data.Pitch = pitch;
    return 1;
}

static void done(mfxSyncPoint sp)
{
    mfxStatus s = p_MFXVideoCORE_SyncOperation(session, sp, 2000);
    if (s) // still "in execution" after two seconds is no better than an error
        end(NOT_HERE, "it did not finish a picture: %d", s);
}

/* ---------------- pictures out ---------------- */

static int pictures; // where they go: a library that prints something must not write into them
static double from, fps, start;
static int width, height;
static long sent;
static unsigned char *i420;

static void put(void)
{
    size_t n = (size_t)width * height * 3 / 2;
    for (size_t at = 0; at < n;) {
        ssize_t k = write(pictures, i420 + at, n - at);
        if (k < 0 && errno == EINTR)
            continue;
        if (k <= 0)
            _exit(0); // nobody wants more
        at += k;
    }
    sent++;
}

static void show(mfxFrameSurface1 *f, mfxSyncPoint sp)
{
    // as FFmpeg's fps filter: each picture has its number; one that skips some repeats the one before, one too many is
    // left out. A little under the half, so that 60 a second become 30 by taking every other one
    double t = (double)f->Data.TimeStamp / 90000 - 10;
    long n = (long)floor((t - from) * fps + 0.499);
    if (t < from - 0.001 || n < sent) { // before the start, or too many: others may still refer to it, so it is decoded
        done(sp);
        return;
    }
    while (sent < n && sent)
        put();
    const mfxFrameInfo *in = &dec.mfx.FrameInfo; // the plug-in may not say what of it is picture
    f->Info.CropX = in->CropX, f->Info.CropY = in->CropY, f->Info.CropW = in->CropW, f->Info.CropH = in->CropH;
    mfxSyncPoint sv = NULL;
    mfxStatus s;
    int busy = 0;
    while ((s = p_MFXVideoVPP_RunFrameVPPAsync(session, f, &out, NULL, &sv)) == MFX_WRN_DEVICE_BUSY) {
        if (++busy > 2000)
            end(NOT_HERE, "the scaler stays busy");
        usleep(1000);
    }
    ok("scaler", s);
    if (!sv)
        end(NOT_HERE, "the scaler gave no picture");
    done(sv);
    unsigned char *u = i420 + (size_t)width * height, *v = u + (size_t)width * height / 4;
    for (int y = 0; y < height; y++)
        memcpy(i420 + (size_t)y * width, out.Data.Y + (size_t)y * out.Data.Pitch, width);
    for (int y = 0; y < height / 2; y++, u += width / 2, v += width / 2) {
        const unsigned char *restrict c = out.Data.UV + (size_t)y * out.Data.Pitch;
        unsigned char *restrict a = u, *restrict b = v;
        for (int x = 0; x < width / 2; x++)
            a[x] = c[2 * x], b[x] = c[2 * x + 1];
    }
    do // a gap before the first one: it fills that too
        put();
    while (sent <= n);
}

// feed decodes one packet, or with NULL what the decoder still holds.
static void feed(mfxBitstream *b)
{
    for (int busy = 0, still = 0;;) {
        mfxFrameSurface1 *work = NULL, *got = NULL;
        mfxSyncPoint sp = NULL;
        for (int i = 0; i < pool_n && !work; i++)
            if (!pool[i].Data.Locked)
                work = &pool[i];
        mfxU32 left = b ? b->DataLength : 0;
        mfxStatus s = work ? p_MFXVideoDECODE_DecodeFrameAsync(session, b, work, &got, &sp) : MFX_WRN_DEVICE_BUSY;
        if (s == MFX_WRN_DEVICE_BUSY) {
            if (++busy > 2000)
                end(NOT_HERE, "the decoder stays busy");
            usleep(1000);
            continue;
        }
        busy = 0;
        if (sp && s >= 0) {
            show(got, sp);
            still = 0;
            continue;
        }
        if (s == MFX_ERR_MORE_DATA) {
            if (b && b->DataLength && b->DataLength < left) // VP9: a hidden picture taken, the shown one still in there
                continue;
            return;
        }
        if (s != MFX_ERR_MORE_SURFACE)
            ok("decoding", s); // another size in the middle too: kk-ffmpeg takes it from there
        if (++still > 64)
            end(NOT_HERE, "the decoder does not go on");
    }
}

static void crash(int sig)
{
    static const char m[] = "graphics chip: crashed\n";
    (void)sig;
    if (write(2, m, sizeof m - 1)) {}
    _exit(CRASHED);
}

int main(int n, char **v)
{
    // no core dump, whatever happens: the head unit counts them against itself
    struct rlimit none = {0, 0};
    prctl(PR_SET_DUMPABLE, 0);
    setrlimit(RLIMIT_CORE, &none);
    static char stack[64 << 10];
    sigaltstack(&(stack_t){.ss_sp = stack, .ss_size = sizeof stack}, NULL);
    struct sigaction c = {.sa_handler = crash, .sa_flags = SA_ONSTACK};
    for (const int *s = (const int[]){SIGSEGV, SIGBUS, SIGFPE, SIGILL, SIGABRT, SIGTRAP, SIGSYS, SIGQUIT, 0}; *s; s++)
        sigaction(*s, &c, NULL);
    signal(SIGPIPE, SIG_IGN);
    if ((pictures = fcntl(1, F_DUPFD_CLOEXEC, 3)) < 0 || dup2(2, 1) < 0)
        end(2, "no way out for the pictures");

    if (n != 5 || sscanf(v[3], "%dx%d", &width, &height) != 2 || width < 16 || height < 16 || width > 4096 || height > 4096 || width & 1 || height & 1 ||
        (fps = atof(v[2])) < 1)
        end(2, "kk-gpu FROM FPS WxH URL");
    from = atof(v[1]);
    if (!(i420 = malloc((size_t)width * height * 3 / 2)))
        end(NOT_HERE, "no memory");

    av_log_set_level(AV_LOG_ERROR);
    avformat_network_init();
    AVFormatContext *file = NULL;
    int e = avformat_open_input(&file, v[4], NULL, NULL);
    if (e < 0)
        end(UNREAD, "the video could not be opened: %s", av_err2str(e));
    AVStream *st = NULL;
    for (unsigned i = 0; i < file->nb_streams; i++) {
        if (!st && file->streams[i]->codecpar->codec_type == AVMEDIA_TYPE_VIDEO)
            st = file->streams[i];
        else
            file->streams[i]->discard = AVDISCARD_ALL;
    }
    if (!st)
        end(NOT_HERE, "no picture in this file");
    int vp9 = st->codecpar->codec_id == AV_CODEC_ID_VP9;
    if (!vp9 && st->codecpar->codec_id != AV_CODEC_ID_H264)
        end(NOT_HERE, "neither H.264 nor VP9");
    open_chip(vp9); // before anything is read: a missing one shows at once

    AVBSFContext *bsf;
    if (av_bsf_alloc(vp9 ? av_bsf_get_by_name("null") : av_bsf_get_by_name("h264_mp4toannexb"), &bsf) < 0 ||
        avcodec_parameters_copy(bsf->par_in, st->codecpar) < 0 || (bsf->time_base_in = st->time_base, av_bsf_init(bsf)) < 0)
        end(NOT_HERE, "the file's kind of H.264 is not known");

    AVPacket *p = av_packet_alloc();
    double tick = av_q2d(st->time_base);
    // times count from the first picture's, as kk-ffmpeg counts them
    while ((e = av_read_frame(file, p)) >= 0 && p->stream_index != st->index)
        av_packet_unref(p);
    if (e < 0)
        end(UNREAD, "the video could not be read: %s", av_err2str(e));
    start = (p->pts == AV_NOPTS_VALUE ? 0 : p->pts) * tick;
    int begun = 0, again = 0;
    if (from > 0) {
        av_packet_unref(p);
        if ((e = av_seek_frame(file, st->index, (int64_t)((from + start) / tick), AVSEEK_FLAG_BACKWARD)) < 0)
            end(UNREAD, "no way to second %.1f: %s", from, av_err2str(e));
    } else
        again = 1;
    while (again || (e = av_read_frame(file, p)) >= 0) {
        again = 0;
        if (p->stream_index != st->index) {
            av_packet_unref(p);
            continue;
        }
        if (av_bsf_send_packet(bsf, p) < 0)
            end(NOT_HERE, "a broken picture");
        while (!av_bsf_receive_packet(bsf, p)) {
            if (begun || (p->flags & AV_PKT_FLAG_KEY && (begun = begin(p, vp9, width, height)))) {
                int64_t t = p->pts == AV_NOPTS_VALUE ? p->dts : p->pts;
                mfxBitstream b = bits(p, t * tick - start);
                feed(&b);
            }
            av_packet_unref(p);
        }
    }
    if (e != AVERROR_EOF || (file->pb && file->pb->error < 0))
        end(UNREAD, "the video could not be read further: %s", av_err2str(e));
    if (!begun)
        end(NOT_HERE, "no key picture");
    feed(NULL);
    _exit(0);
}
