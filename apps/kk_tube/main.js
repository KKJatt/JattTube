'use strict';
/**
 * JattTube - YouTube on the centre screen for passengers, parked or in motion.
 * JattTube was made by KKJatt.
 *
 * Pages: Home (what YouTube recommends, once signed in with a code on a phone), Player (the video over the whole screen, controls on a tap; USA + Yellow Hummer H2 JATTTUBE splash when idle),
 * Search (keyboard, results with previews), Queue, Phone (a QR code that opens JattTube's own page on a phone, and a TV
 * code for the YouTube app: either is then the remote). kk-tubed (native/tubed) finds, decodes and plays; this app shows its frames (renderer op VIDEO).
 */
const mgu = require('./kit/mgu');
const G = require('./kit/gauges');
const rec = require('./kit/record');
const qr = require('./kit/qr');
const { withAlpha } = require('./kit/canvas');
const { cardSheet, listSheet } = require('./kit/sheet');
const { Client } = require('./client');
const { clean: cleanText, time, wrap: wrapText } = require('./text');

const W = 1600, H = 520;
const VIDEO = 1, SHEET = 2;
const TABS = ['Home', 'Player', 'Search', 'Queue', 'Phone'];
const HOME = 0, PLAYER = 1, SEARCH = 2, QUEUE = 3, PHONE = 4;
const HUD_MS = 5000;
const TH = { w: 280, h: 158, px: 294, py: 220, rows: 2, k: 0.9, y: 120 };
const PY = TH.py * TH.k;                             // from one row of cards to the next
const SHEET_ROWS = 6, SHEET_PY = 160;                // the previews' sheet (native/tubed/thumbs.go): row r of a page is its row r % 6
const KEYS = ['1234567890', 'qwertyuiop', 'asdfghjkl', 'zxcvbnm-\''];

mgu.run({
    async start(ctx) {
        const { ui, log, settings, display } = ctx;
        rec.setVideo(VIDEO, process.env.KK_VIDEO || '/dev/shm/mgu-video-kktube');
        rec.setVideo(SHEET, (process.env.KK_VIDEO || '/dev/shm/mgu-video-kktube') + '-sheet');

        const c = new Client(log);
        let tab = PLAYER, hudT = 0, scrub = null, seekRect = null, volT = 0;
        let cols = 5, gridX = 20;
        let query = '', keyboard = true, busy = false, busyT = 0, resError = '', asked = 0, sheetFor = '', sheetN = 0, have = [], added = {};
        let queueY = 0, queueShow = false;
        let code = '', codeT = 0, codeError = '', codeBusy = false;
        let calmOf = '', calmT = 0;
        let acc = null, accT = 0, begun = false;                        // the YouTube account, as the player last told
        let homeAt = 0, homeError = '', homeBusy = false, homeT = 0, homeN = 0;
        // a list of videos that scrolls: how far down (y, at most max), and the videos after these: none (end), or asked for (busy)
        const feed = () => ({ l: [], y: 0, max: 0, end: false, busy: false, t: 0, wait: 0 });
        const recs = feed(), hits = feed();                              // Home's, and what a search found
        let hitsOf = '', part = false;                                   // the search they are of; its answer is not whole yet
        let trail = [], speed = 0, upward = false, glideT = 0, aim = null, focusWas = null; // the finger's last moves, and what they set going
        let plusOn = '', caught = false;                                 // the finger went down on a card's plus; it stopped a page on the move
        let dirty = true, drawnT = 0, moving = false, placeWas = null;   // see the loop: a page is drawn again when something changed
        let skipTo = null, skipT = null, skipId = '', skipBy = 0, tapT = 0;
        let quietT = 0, page = { urls: [], why: '' }, pageT = 0, pageAt = 0, qrOf = '', qrCode = null;

        // the screen was touched just now (never for longer, should the car's clock be set back meanwhile)
        const redraw = () => { dirty = true; };
        c.on('change', redraw);
        const touched = () => { const d = Date.now() - hudT; return d >= 0 && d < HUD_MS; };

        const viewing = () => tab === PLAYER && !display.sheet && display.active('MAIN');
        const beat = () => c.send('hb', { view: viewing() });
        setInterval(beat, 1000);

        // Automatic: no more lines than the screen has; 0 until the renderer has told its size
        const height = () => {
            const q = parseInt(settings.get('quality'), 10), g = display.gpu;
            return q || (g && g.ready && g.screen ? (g.screen.h > 720 ? 1080 : 720) : 0);
        };
        let pushed = 0;
        const push = () => {
            c.send('set', { height: pushed = height(), sound: settings.get('soundon') === false ? 'off' : 'auto', auto: settings.get('autoplay') || 'on' });
        };
        c.on('up', () => {
            if (display.gpu && display.gpu.renewVideos) display.gpu.renewVideos();
            sheetFor = ''; have = []; recs.busy = hits.busy = part = false;
            push(); beat();
            if (busy) { busyT = Date.now(); askSearch(++asked); }
            codeBusy = false; codeT = 0; // an answer on its way was lost with the connection
            if (tab === PHONE) { wantCode(); wantPage(); }
            if (homeBusy) askHome(false);
        });
        // the car was off meanwhile: the first page, nothing left of the last drive
        c.on('fresh', () => {
            asked++; query = ''; keyboard = true; busy = false; restart(hits, []); resError = ''; sheetFor = ''; added = {}; queueY = 0;
            recs.l = []; homeError = ''; homeBusy = false; homeN++;
            go(first());
        });
        settings.onChange((k) => { redraw(); if (k === 'theme') memo.clear(); if (k === 'quality' || k === 'soundon' || k === 'autoplay') push(); });

        const go = (i) => {
            if (i === QUEUE && tab !== QUEUE) queueShow = true;
            tab = i; hudT = Date.now(); scrub = null; speed = 0; aim = null; redraw();
            if (i === PHONE) { wantCode(); wantPage(); }
            if (i === HOME && acc && acc.state === 'in') askHome(false);
            beat();
        };
        /** the page to begin with: somebody signed in for the recommendations */
        const first = () => (acc && acc.state === 'in' ? HOME : PLAYER);
        ctx.onTab((i) => { begun = true; go(i); });

        /* ---------------- drawing helpers ---------------- */
        const B = { font: 'bold' }, L = { font: 'label' };
        // a flat theme (Fiona): M Power's plain buttons, 6 px corners and thin lines; the others keep their own look
        const soft = (t, r) => (t.flat ? Math.min(6, r) : r);
        const spinner = (cv, t, x, y, r) => { moving = true; const a = (Date.now() / 3) % 360; cv.arc(x, y, r - 5, r, a, a + 260, t.sel || t.accent, { round: true }); };
        const icon = (cv, kind, x, y, s, col) => {
            const tri = (d) => cv.quad([[x - d * s * 0.7, y - s], [x + d * s * 0.9, y], [x + d * s * 0.9, y], [x - d * s * 0.7, y + s]], col);
            if (kind === 'play') tri(1);
            else if (kind === 'pause') { cv.fillRect(x - s * 0.75, y - s, s * 0.5, s * 2, col); cv.fillRect(x + s * 0.25, y - s, s * 0.5, s * 2, col); }
            else if (kind === 'next' || kind === 'prev') { const d = kind === 'next' ? 1 : -1; tri(d); cv.fillRect(x + d * s * 1.05 - s * 0.12, y - s, s * 0.28, s * 2, col); }
        };
        /** ten seconds back or on: an open ring with its arrow, and the number in it */
        const jump = (cv, t, d, x, y, r) => {
            const col = t.text, q = r * 0.6, s = r * 0.26;
            cv.circle(x, y, r, '#ffffff1f');
            cv.arc(x, y, q - 1.5, q + 1.5, d > 0 ? 55 : 0, d > 0 ? 360 : 305, col, {});
            cv.fill([[x + d * s * 1.5, y - q], [x - d * s * 0.2, y - q - s], [x - d * s * 0.2, y - q + s]], col);
            cv.text('10', x, y + r * 0.2, r * 0.56, col, { align: 'center', font: 'bold', literal: true });
            cv.target(x - r, y - r, 2 * r, 2 * r, () => skip(d * 10), d > 0 ? 'on10' : 'back10', r);
        };
        /** taps add up and are sent as one jump: each jump loads anew */
        const skip = (by) => {
            const p = c.p;
            hudT = Date.now(); redraw();
            if (!p || !p.item || !(p.duration > 0)) return;
            if (skipTo === null || skipId !== p.item.id) { skipTo = c.pos(); skipId = p.item.id; skipBy = 0; }
            skipBy += by;
            skipTo = Math.max(0, Math.min(p.duration - 1, skipTo + by));
            clearTimeout(skipT);
            skipT = setTimeout(() => {
                const at = skipTo;
                skipTo = null; redraw();
                if (c.p && c.p.item && c.p.item.id === skipId) seekTo(at);
            }, 450);
        };
        const seekTo = (at) => { c.send('seek', { t: at }); c.p.pos = at; c.p.state = 'loading'; c.at = Date.now(); };
        const round = (cv, t, kind, x, y, r, run, off) => {
            cv.circle(x, y, r, off ? '#ffffff0a' : '#ffffff1f');
            icon(cv, kind, x, y, r * 0.36, off ? withAlpha(t.text, 0.3) : t.text);
            if (!off) cv.target(x - r, y - r, 2 * r, 2 * r, () => { hudT = Date.now(); run(); }, kind, r);
        };
        const pill = (cv, t, x, y, w, h, label, run, key) => {
            cv.roundRect(x, y, w, h, soft(t, 8), '#ffffff1f');
            cv.text(label, x + w / 2, y + h / 2 + h * 0.15, Math.min(26, h * 0.42), t.text, { align: 'center', font: t.flat ? 'bold' : 'label' });
            cv.target(x, y, w, h, () => { hudT = Date.now(); run(); }, key || label, soft(t, 8));
        };
        // what the last frames had is not worked out again
        const memo = new Map();
        const keep = (key, make) => {
            let v = memo.get(key);
            if (v === undefined) { if (memo.size > 600) memo.clear(); v = make(); memo.set(key, v); }
            return v;
        };
        const clean = (s, other) => keep('c' + (other || '') + '\n' + (s || ''), () => cleanText(s, other));
        const wrap = (cv, s, size, w, n, opt) => keep([cv.textScale || 1, size, Math.round(w), n, opt && opt.font, s].join('\n'), () => wrapText(cv, s, size, w, n, opt));
        const titleOf = (it) => clean(it.title, clean(it.channel, it.title ? 'Untitled video' : 'Loading title'));

        const star = (cv, cx, cy, r, col) => {
            const pts = [];
            for (let i = 0; i < 10; i++) {
                const a = -Math.PI / 2 + i * Math.PI / 5, rad = i % 2 === 0 ? r : r * 0.39;
                pts.push([cx + Math.cos(a) * rad, cy + Math.sin(a) * rad]);
            }
            cv.fill(pts, col);
        };

        /** Opening splash logo: USA Stars & Stripes + Yellow Hummer H2 + JATTTUBE emblem */
        const drawHero = (cv) => {
            const bx = 220, by = 52, bw = 1160, bh = 316, cx = W / 2;
            const fx = bx + 8, fy = by + 8, fw = bw - 16, sh = 26;
            cv.roundRect(bx, by, bw, bh, 20, '#081020');

            // USA stripes & navy blue canton with 18 white 5-point stars
            for (let i = 0; i < 9; i++) cv.fillRect(fx, fy + i * sh, fw, sh + 0.5, i % 2 === 0 ? '#a61932' : '#d8e0ee');
            cv.fillRect(fx, fy, 420, sh * 5, '#0a2e5c');
            for (let r = 0; r < 3; r++) for (let k = 0; k < 6; k++) star(cv, fx + 38 + k * 68, fy + 24 + r * 41, 10, '#f4f7fc');
            cv.gradientRect(fx, fy, fw, sh * 9, [[0, '#050a162e'], [0.65, '#050a1678'], [1, '#070b16dc']]);

            // Asphalt road & yellow highway lane dashes
            cv.fillRect(fx, fy + 234, fw, 66, '#0b0f18');
            cv.fillRect(fx, fy + 234, fw, 2, '#ffffff24');
            for (let dx = fx + 36; dx < fx + fw - 70; dx += 110) {
                if (Math.abs(dx + 24 - cx) > 250) cv.roundRect(dx, fy + 266, 52, 5, 2, '#ffd00080');
            }

            // Top-right creator tag
            cv.roundRect(bx + bw - 252, fy + 12, 232, 34, 10, '#080d1acc');
            cv.strokeRoundRect(bx + bw - 252, fy + 12, 232, 34, 10, 1.5, '#ffd00088');
            cv.text('USA  ·  BY KKJATT', bx + bw - 136, fy + 36, 18, '#ffd000', { align: 'center', font: 'bold', spacing: 1.5, literal: true });

            // Yellow Hummer H2: wide mud-terrain tires & square tow mirrors
            cv.roundRect(cx - 210, 200, 68, 96, 12, '#12151c');
            cv.roundRect(cx + 142, 200, 68, 96, 12, '#12151c');
            for (let ty = 212; ty < 284; ty += 16) {
                cv.fillRect(cx - 212, ty, 10, 7, '#262c38');
                cv.fillRect(cx + 202, ty, 10, 7, '#262c38');
            }
            cv.roundRect(cx - 210, 122, 42, 24, 5, '#181c26'); cv.fillRect(cx - 170, 131, 22, 8, '#181c26');
            cv.roundRect(cx + 168, 122, 42, 24, 5, '#181c26'); cv.fillRect(cx + 148, 131, 22, 8, '#181c26');

            // Black fender flares, boxy Yellow H2 cabin, roof bar & 5 amber roof clearance lights
            cv.roundRect(cx - 198, 166, 396, 78, 18, '#171b24');
            cv.quad([[cx - 138, 84], [cx + 138, 84], [cx + 156, 148], [cx - 156, 148]], '#ffd000');
            cv.roundRect(cx - 144, 74, 288, 13, 5, '#171b24');
            [-106, -40, 0, 40, 106].forEach((lx) => {
                cv.circle(cx + lx, 80, 5.5, '#ff9500');
                cv.circle(cx + lx, 80, 2.5, '#fff0a0');
            });

            // Flat upright tinted windshield + glass reflection + hood & black H2 hood louver
            cv.quad([[cx - 124, 94], [cx + 124, 94], [cx + 138, 142], [cx - 138, 142]], '#0d1626');
            cv.quad([[cx - 98, 96], [cx - 56, 96], [cx - 80, 140], [cx - 116, 140]], '#ffffff29');
            cv.fillRect(cx - 1.5, 94, 3, 48, '#171b24');
            cv.quad([[cx - 158, 145], [cx + 158, 145], [cx + 182, 176], [cx - 182, 176]], '#ffd000');
            cv.line(cx - 156, 146, cx + 156, 146, 2.5, '#fff078');
            cv.quad([[cx - 70, 150], [cx + 70, 150], [cx + 80, 167], [cx - 80, 167]], '#181c24');

            // Chrome 7-slot Hummer H2 grille & round xenon headlights
            cv.roundRect(cx - 182, 171, 364, 54, 10, '#ffd000');
            cv.roundRect(cx - 162, 176, 324, 44, 8, '#dce4f0');
            for (let s = -3; s <= 3; s++) cv.roundRect(cx + s * 24 - 8, 182, 16, 32, 3, '#12161f');
            [-1, 1].forEach((d) => {
                cv.circle(cx + d * 122, 198, 16, '#1c2230');
                cv.circle(cx + d * 122, 198, 13, '#bfe3ff');
                cv.circle(cx + d * 122, 198, 8, '#ffffff');
                cv.circle(cx + d * 149, 198, 4.5, '#ffa600');
            });

            // Steel front bumper, bull bar, silver skid plate & red tow hooks
            cv.roundRect(cx - 190, 222, 380, 38, 10, '#1a1f28');
            cv.strokeRoundRect(cx - 94, 178, 188, 54, 10, 5, '#222834');
            cv.quad([[cx - 92, 236], [cx + 92, 236], [cx + 74, 268], [cx - 74, 268]], '#aeb8c8');
            [-108, 108].forEach((hx) => cv.roundRect(cx + hx - 7, 232, 14, 20, 3, '#e5192a'));

            // Bold "JATTTUBE" front logo plaque
            const pw = 510, ph = 78, px = cx - pw / 2, py = 272;
            cv.roundRect(px, py, pw, ph, 16, '#070b16f0');
            cv.strokeRoundRect(px, py, pw, ph, 16, 2.5, '#ffd000cc');
            const opt = { font: 'bold', spacing: 3, literal: true };
            const wJ = cv.textWidth('JATT', 52, opt), wT = cv.textWidth('TUBE', 52, opt);
            const padT = 18, gap = 14, playW = 46;
            let tx = cx - (playW + 14 + wJ + gap + wT + padT * 2) / 2;
            cv.roundRect(tx, py + 17, playW, 44, 10, '#e5192a');
            cv.fill([[tx + 17, py + 28], [tx + 17, py + 50], [tx + 34, py + 39]], '#ffffff');
            tx += playW + 14;
            cv.text('JATT', tx, py + 57, 52, '#ffffff', opt);
            tx += wJ + gap;
            cv.roundRect(tx, py + 13, wT + padT * 2, 52, 12, '#e5192a');
            cv.text('TUBE', tx + padT, py + 57, 52, '#ffffff', opt);
            cv.strokeRoundRect(bx, by, bw, bh, 20, 2, '#ffffff38');
        };

        const seekBar = (cv, t, x, y, w) => {
            const p = c.p, d = p.duration, at = scrub !== null ? scrub : skipTo !== null ? skipTo : c.pos(), f = d > 0 ? Math.max(0, Math.min(1, at / d)) : 0;
            const S = t.sel || t.accent, h = scrub !== null ? 12 : 8;
            const er = t.flat ? 1 : h / 2;
            cv.roundRect(x, y - h / 2, w, h, er, t.flat ? '#ffffff40' : '#ffffff33');
            const g = d > 0 && p.picture ? Math.min(1, (c.pos() + (p.buf || 0)) / d) : 0; // what is loaded already
            if (g > f) cv.roundRect(x, y - h / 2, w * g, h, er, '#ffffff59');
            if (f > 0) cv.roundRect(x, y - h / 2, Math.max(h, w * f), h, er, S);
            cv.circle(x + w * f, y, scrub !== null ? 17 : 12, '#ffffff');
            cv.text(time(at), x, y + 38, 22, t.text, L);
            cv.text(d > 0 ? time(d) : '', x + w, y + 38, 22, t.dim, { align: 'right', font: 'label' });
            seekRect = d > 0 ? { x, y: y - 34, w, h: 68, d } : null;
        };
        const transport = (cv, t, x, y, r) => {
            const p = c.p, on = p.state === 'playing' || (p.state === 'loading' && p.want !== false);
            round(cv, t, 'prev', x - r * 5, y, r * 0.8, () => c.send('prev'));
            if (p.duration > 0) { jump(cv, t, -1, x - r * 2.5, y, r * 0.9); jump(cv, t, 1, x + r * 2.5, y, r * 0.9); }
            round(cv, t, on ? 'pause' : 'play', x, y, r, () => { p.want = !on; c.send(on ? 'pause' : 'play'); });
            round(cv, t, 'next', x + r * 5, y, r * 0.8, () => c.send('next'), !p.more && p.index >= p.count - 1);
        };
        const volume = (cv, t, x, y) => {
            const v = c.p.volume, set = (n) => { volT = Date.now(); c.send('volume', { v: Math.max(0, Math.min(100, n)) }); };
            pill(cv, t, x, y, 58, 50, '-', () => set(v - 5), 'vol-');
            cv.text(v + '%', x + 100, y + 33, 22, t.text, { align: 'center', font: 'label' });
            pill(cv, t, x + 142, y, 58, 50, '+', () => set(v + 5), 'vol+');
        };
        // the car's own knob counts while its player plays: no second volume then
        const sounds = (cv, t, x, y) => {
            const on = settings.get('soundon') !== false;
            pill(cv, t, x, y, 160, 50, on ? 'Sound: On' : 'Sound: Off', () => settings.set('soundon', !on), 'sound');
            if (!c.p.car) volume(cv, t, x + 178, y);
        };
        // a video without sound says why, so that one photo tells it
        const quiet = (cv, t, x, y) => {
            const why = c.p.state === 'playing' && settings.get('soundon') !== false ? clean(c.info.quiet) : '';
            if (!why) { quietT = 0; return; }
            if (!quietT) quietT = Date.now();
            if (Date.now() - quietT < 4000 && !/just started/.test(why)) return;       // (gone with the next try, most often)
            const s = wrap(cv, 'No sound yet: ' + why, 22, 1240, 1, L)[0], sw = cv.textWidth(s, 22, L) + 44;
            cv.roundRect(x - sw / 2, y - 30, sw, 44, soft(t, 22), '#000000b8');
            cv.text(s, x, y, 22, t.text, { align: 'center', font: 'label' });
        };
        // the car's volume while its knob or the wheel's keys are used: the car's own pop-up is behind this page
        let knob = null;
        c.on('knob', (m) => { knob = { v: Math.max(0, Math.min(100, Number(m.v) || 0)), muted: !!m.muted, t: Date.now() }; });
        const drawKnob = (cv, t) => {
            const d = knob ? Date.now() - knob.t : -1;
            if (d < 0 || d > 2200) return;
            const pl = cv.place, over = !!(pl && pl.full), top = over ? -pl.oy / pl.scale : 0, S = t.sel || t.accent;
            const w = 270, h = 40, x = W / 2 - w / 2, y = top + (over ? 18 : 56), my = y + h / 2, bx = x + 46, bw = 166, f = knob.muted ? 0 : knob.v / 100;
            cv.roundRect(x, y, w, h, soft(t, h / 2), t.flat ? withAlpha(t.panelTop, 0.92) : '#12151ce6');
            cv.roundRect(x + 16, my - 4, 6, 8, 1, '#ffffff');
            cv.fill([[x + 20, my - 4], [x + 28, my - 10], [x + 28, my + 10], [x + 20, my + 4]], '#ffffff');
            if (knob.muted) cv.line(x + 14, my + 11, x + 32, my - 11, 3, '#ff4d4d');
            cv.roundRect(bx, my - 3, bw, 6, 3, '#ffffff38');
            if (f > 0) cv.roundRect(bx, my - 3, Math.max(6, bw * f), 6, 3, S);
            cv.text(knob.muted ? 'Mute' : String(knob.v), x + w - 29, my + 7, knob.muted ? 17 : 20, '#ffffff', { align: 'center', font: 'bold' });
        };
        const sides = (cv) => {
            const pl = cv.place;
            return pl && pl.full && pl.w > 2400 ? { l: -pl.ox / pl.scale + 30, r: (pl.w - pl.ox) / pl.scale - 30 } : { l: 20, r: 1580 };
        };
        const note = (cv, t, y, head, lines) => {
            cv.text(head, W / 2, y, 38, t.text, { align: 'center', font: 'bold' });
            lines.forEach((l, i) => cv.text(l, W / 2, y + 48 + i * 34, 24, t.dim, { align: 'center', font: 'label' }));
        };

        /* ---------------- pages ---------------- */
        const drawVideo = (cv, t) => {
            const pl = cv.place, p = c.p, k = pl.scale;
            const x0 = -pl.ox / k, y0 = -pl.oy / k, w = pl.w / k, h = pl.h / k, x1 = x0 + w, y1 = y0 + h;
            cv.fillRect(x0, y0, w, h, '#000000');
            if (p.picture) {
                const size = settings.get('size'), a = p.w > 0 && p.h > 0 ? p.w / p.h : 16 / 9, full = Math.max(1, w / (h * a));
                const z = size === 'fill' ? full : size === 'zoom' ? Math.min(4 / 3, full) : 1;
                const vh = Math.min(h, w / a) * z, vw = vh * a;
                cv.video(VIDEO, x0 + (w - vw) / 2, y0 + (h - vh) / 2, vw, vh, 0);
            }
            quiet(cv, t, x0 + w / 2, y0 + 112);
            if (p.state === 'loading') {
                spinner(cv, t, x0 + w / 2, y0 + h / 2, 34);
                if (p.weak) {
                    const sw = cv.textWidth('Weak connection', 24, L) + 44;
                    cv.roundRect(x0 + (w - sw) / 2, y0 + h / 2 + 52, sw, 44, soft(t, 22), '#000000b8');
                    cv.text('Weak connection', x0 + w / 2, y0 + h / 2 + 82, 24, t.text, { align: 'center', font: 'label' });
                }
            }
            const hud = !hiding() && (p.state !== 'playing' || scrub !== null || skipTo !== null || touched());
            if (!hud) { seekRect = null; return; }
            cv.gradientRect(x0, y0, w, 130, [[0, '#000000d9'], [1, '#00000000']]);
            cv.gradientRect(x0, y1 - 240, w, 240, [[0, '#00000000'], [0.55, '#000000c0'], [1, '#000000f0']]);
            [HOME, SEARCH, QUEUE, PHONE].forEach((i, n) => pill(cv, t, x0 + 28 + n * 142, y0 + 22, 130, 52, TABS[i], () => go(i)));
            if (p.picture && p.q > 0) cv.text(p.q + 'p', x0 + 608, y0 + 56, 24, t.dim, L);
            const phones = c.info.phones || [];
            if (phones.length) cv.text('Linked: ' + clean(phones[0], 'phone'), x1 - 30, y0 + 55, 22, t.dim, { align: 'right', font: 'label' });
            const tw = w - 60 - 240;
            cv.text(wrap(cv, titleOf(p.item), 30, tw, 1, B)[0], x0 + 30, y1 - 176, 30, t.text, B);
            const sub = p.state === 'error' ? clean(p.error, 'This video does not play') : clean(p.item.channel) + (p.slow ? '   Playing slowly on this head unit' : '');
            cv.text(wrap(cv, sub, 22, tw, 1, L)[0] || '', x0 + 30, y1 - 144, 22, p.state === 'error' ? t.warn : t.dim, L);
            seekBar(cv, t, x0 + 30, y1 - 112, w - 60);
            transport(cv, t, x0 + w / 2, y1 - 42, 34);
            if (skipTo !== null) cv.text((skipBy > 0 ? '+' : '') + skipBy + ' s', x0 + w * (skipBy > 0 ? 0.75 : 0.25), y0 + h / 2 + 10, 44, '#ffffff', { align: 'center', font: 'bold', literal: true });
            sounds(cv, t, x1 - (p.car ? 190 : 408), y1 - 66);
        };

        const drawSound = (cv, t) => {
            const p = c.p;
            quiet(cv, t, W / 2, 50);
            cv.text('JattTube  ·  Now playing', W / 2, 96, 24, t.dim, { align: 'center', font: 'label' });
            const lines = wrap(cv, titleOf(p.item), 44, 1300, 2, B);
            lines.forEach((l, i) => cv.text(l, W / 2, 176 + i * 54, 44, t.text, { align: 'center', font: 'bold' }));
            const sub = p.state === 'error' ? clean(p.error, 'This video does not play') : clean(p.item.channel);
            cv.text(sub, W / 2, 176 + lines.length * 54, 26, p.state === 'error' ? t.warn : t.dim, { align: 'center', font: 'label' });
            seekBar(cv, t, 200, 330, 1200);
            transport(cv, t, W / 2, 440, 50);
            if (p.state === 'loading') spinner(cv, t, W / 2 + 330, 376, 18);
            sounds(cv, t, p.car ? 1200 : 1100, 415);
        };

        /** how many cards fit; sets cols and gridX */
        const measure = (cv) => {
            const k = TH.k, side = sides(cv);
            cols = Math.min(7, Math.floor((side.r - side.l + (TH.px - TH.w) * k) / (TH.px * k)));
            const sw = ((cols - 1) * TH.px + TH.w) * k;
            gridX = (side.l + side.r - sw) / 2;
            return { per: cols * TH.rows, sw, sh: ((TH.rows - 1) * TH.py + TH.h) * k };
        };
        /**
         * The videos' cards with their previews, scrolled down by y, on the page from TH.y - 6 to bottom: a tap plays, the
         * plus adds to the queue. ahead: how many rows below the ones in sight are fetched already, or -1: the ones above.
         */
        const drawGrid = (cv, t, all, y, bottom, ahead, m) => {
            const S = t.sel || t.accent, k = TH.k, top = TH.y - 6, w = TH.w * k, h = TH.h * k, rows = Math.ceil(all.length / cols);
            const r0 = Math.floor(y / PY), r1 = Math.min(rows - 1, Math.floor((y + bottom - TH.y - 1) / PY));
            const cell = (n) => (Math.floor(n / cols) % SHEET_ROWS) * cols + n % cols;
            // the rows in sight first, then the ones to come, then the one just left; on the way up the ones above come first
            const want = [], also = (r) => { if (r >= 0 && r < rows && want.length < SHEET_ROWS) want.push(r); };
            for (let r = r0; r <= r1; r++) also(r);
            if (ahead < 0) [r0 - 1, r0 - 2, r1 + 1].forEach(also);
            else { for (let r = r1 + 1; r <= r1 + ahead; r++) also(r); also(r0 - 1); }
            const ids = [], at = [];
            want.forEach((r) => all.slice(r * cols, (r + 1) * cols).forEach((it, i) => { ids.push(it.id); at.push(cell(r * cols + i)); }));
            const key = cols + ':' + at.join() + ':' + ids.join();
            if (sheetFor !== key) {
                sheetFor = key;
                ids.forEach((id, i) => { if (have[at[i]] !== id) have[at[i]] = ''; });
                c.send('thumbs', { n: ++sheetN, ids, at, cols });
            }
            for (let r = r0; r <= r1; r++) {
                const ry = TH.y + r * PY - y, a = Math.max(top, ry), b = Math.min(bottom, ry + h);
                if (b <= a) continue;
                cv.clip(gridX, a, m.sw, b - a);
                cv.video(SHEET, gridX, ry - (r % SHEET_ROWS) * SHEET_PY * k, m.sw, SHEET_ROWS * SHEET_PY * k, 0);
            }
            cv.clip(gridX - 2, top, m.sw + 4, bottom - top);
            for (let n = r0 * cols; n < (r1 + 1) * cols; n++) {
                const i = n % cols, x = gridX + i * TH.px * k, cy = TH.y + Math.floor(n / cols) * PY - y, it = all[n];
                if (i) cv.fillRect(x - (TH.px - TH.w) * k - 1, cy - 1, (TH.px - TH.w) * k + 2, h + 2, t.bg);
                if (!it) { cv.fillRect(x - 1, cy - 1, w + 2, h + 2, t.bg); continue; }
                if (have[cell(n)] !== it.id) cv.fillRect(x, cy, w, h, '#101010'); // not there yet: never another video's
                const dur = it.live ? 'LIVE' : it.duration ? time(it.duration) : '';
                if (dur) {
                    const dw = cv.textWidth(dur, 18, L) + 14;
                    cv.roundRect(x + w - dw - 6, cy + h - 32, dw, 26, 5, it.live ? (t.flat ? withAlpha(S, 0.9) : '#c4001acc') : '#000000cc');
                    cv.text(dur, x + w - 13, cy + h - 13, 18, '#ffffff', { align: 'right', font: 'label' });
                }
                wrap(cv, titleOf(it), 18, w - 4, 2, L).forEach((l, j) => cv.text(l, x + 2, cy + h + 20 + j * 20, 18, t.text, L));
                const a = Math.max(top, cy), b = Math.min(bottom, cy + h + 44);
                if (b - a > 10) {
                    cv.target(x, a, w, b - a, () => {
                        const plus = plusOn === it.id, stop = caught;
                        plusOn = ''; caught = false;
                        if (plus) add(it); else if (!stop) { c.send('open', { item: it }); go(PLAYER); }
                    }, 'res' + n, 6);
                }
                const inq = added[it.id];
                cv.circle(x + w - 24, cy + 24, 19, inq ? withAlpha(t.flat ? t.accent2 : S, 0.95) : '#000000b3');
                if (inq) cv.polyline([[x + w - 33, cy + 24], [x + w - 26, cy + 31], [x + w - 15, cy + 17]], 3, '#ffffff');
                else { cv.fillRect(x + w - 33, cy + 22.5, 18, 3, '#ffffff'); cv.fillRect(x + w - 25.5, cy + 15, 3, 18, '#ffffff'); }
            }
            cv.noclip();
        };
        c.on('thumbs', (m) => { if (m.n === sheetN) have = m.in || []; });
        const add = (it) => { if (!added[it.id]) { added[it.id] = true; c.send('add', { item: it }); redraw(); } };
        /** the video whose plus is at x, y: '' for none */
        const plusAt = (all, y, x, py) => {
            const i = Math.floor((x - gridX) / (TH.px * TH.k)), r = Math.floor((py - TH.y + y) / PY), it = i >= 0 && i < cols && r >= 0 ? all[r * cols + i] : null;
            return it && Math.abs(x - (gridX + i * TH.px * TH.k + TH.w * TH.k - 24)) < 32 && Math.abs(py - (TH.y + r * PY - y + 24)) < 32 ? it.id : '';
        };
        const drawSearch = (cv, t) => {
            searchLate();
            const S = t.sel || t.accent, m = measure(cv), sw = m.sw;
            const left = gridX, fw = keyboard ? sw : sw - 210;
            cv.roundRect(left, 54, fw, 54, soft(t, 10), '#ffffff14');
            if (t.flat) cv.fillRect(left, 106, fw, 2, keyboard ? S : t.line);
            else cv.strokeRoundRect(left, 54, fw, 54, 10, 1.5, keyboard ? S : '#ffffff33');
            let q = query;
            while (q && cv.textWidth(q, 28, L) > fw - 50) q = q.slice(1);
            cv.text(q || 'Search YouTube', left + 20, 91, 28, query ? t.text : t.dim, L);
            if (keyboard && query && Date.now() % 1000 < 550) cv.fillRect(left + 24 + cv.textWidth(q, 28, L), 66, 3, 32, t.flat ? t.accent2 : S);
            cv.target(left, 54, fw, 54, () => { keyboard = true; }, 'field', soft(t, 10));
            if (keyboard) return drawKeys(cv, t);
            pill(cv, t, left + fw + 15, 54, 195, 54, 'New search', () => { query = ''; keyboard = true; }, 'new');
            if (busy) { spinner(cv, t, W / 2, 290, 36); return undefined; }
            if (resError || !hits.l.length) { note(cv, t, 270, resError ? 'The search did not work' : 'Nothing found', [resError || 'Try other words.']); return undefined; }
            drawFeed(cv, t, hits, m, part);
            return undefined;
        };

        /* ---------------- lists that scroll ---------------- */
        /** the list on the screen, null for none */
        const feedNow = () => (tab === HOME ? recs : tab === SEARCH && !keyboard && !busy ? hits : null);
        /** another list, from its top */
        const restart = (f, l) => { f.l = l; f.y = 0; f.end = f.busy = false; f.wait = 0; speed = 0; upward = false; aim = null; };
        /** the same list, perhaps with more after it, stays where it is */
        const renew = (f, l) => { if (f.l.length && f.l.every((x, i) => l[i] && l[i].id === x.id)) f.l = l; else restart(f, l); };
        // the videos after these: asked for while there are still some rows to go
        const askMore = (f) => {
            f.busy = true; f.t = Date.now();
            c.send('more', Object.assign({ n: f === recs ? homeN : asked, i: f.l.length, id: f.l[f.l.length - 1].id }, f === hits ? { q: hitsOf } : {}));
        };
        c.on('more', (m) => {
            const f = m.q ? hits : recs;
            if (m.n !== (m.q ? asked : homeN) || !f.busy) return;
            const seen = new Set(f.l.map((x) => x.id)), l = m.error ? [] : m.items.filter((x) => !seen.has(x.id));
            f.busy = false; f.t = Date.now(); f.wait = l.length ? 0 : Math.min(60000, Math.max(5000, f.wait * 2));
            if (!m.error) { f.l = f.l.concat(l); f.end = !!m.end; }
        });
        /** the page goes on after the finger has left it, slower and slower; or to the card the controller is on */
        const glide = () => {
            const now = Date.now(), dt = Math.max(0, Math.min(60, now - glideT)), f = feedNow();
            glideT = now;
            if (!f || display.sheet) { speed = 0; aim = null; trail = []; return; }
            if (display.dragging) return;
            if (trail.length) { // the finger has just left
                const end = trail[trail.length - 1].t, l = trail.filter((q) => end - q.t < 100);
                if (now - end < 80 && l.length > 1) speed = Math.max(-4, Math.min(4, l.slice(1).reduce((a, q) => a + q.dy, 0) / Math.max(15, end - l[0].t)));
                trail = [];
            }
            const was = f.y;
            if (speed) { f.y += speed * dt; speed *= Math.exp(-dt / 400); if (Math.abs(speed) < 0.03) speed = 0; }
            if (aim !== null) { f.y += (aim - f.y) * 0.35; if (Math.abs(aim - f.y) < 1) { f.y = aim; aim = null; } }
            f.y = Math.max(0, Math.min(f.max, f.y));
            if (f.y !== was) { upward = f.y < was; redraw(); }
            if (f.y === (speed < 0 ? 0 : f.max)) speed = 0;
        };
        /** the list's cards, its scroll bar, and more videos in time; hold: not to be asked for now */
        const drawFeed = (cv, t, f, m, hold) => {
            const rows = Math.ceil(f.l.length / cols), bottom = G.pageBottom(cv), view = bottom - TH.y;
            f.max = Math.max(0, rows * PY - 8 + (f.end ? 0 : 70) - view);
            f.y = Math.min(f.y, f.max);
            // the controller on a card that is not whole: the page moves, and the next row shows
            if (display.focusKey !== focusWas) {
                focusWas = display.focusKey;
                const on = /^tgt:res(\d+)$/.exec(focusWas || ''), r = on ? Math.floor(on[1] / cols) : 0;
                if (on) aim = Math.max(0, Math.min(f.max, Math.max((r + 1) * PY + 30 - view, Math.min(f.y, r * PY - 30))));
            }
            // who does not scroll pays for one row more than there is to see; who does never waits at the end
            if (!f.end && !f.busy && !hold && Math.floor(f.y / PY) + (f.y > 0 ? 7 : 4) > rows && (Date.now() - f.t > f.wait || Date.now() < f.t)) askMore(f);
            drawGrid(cv, t, f.l, f.y, bottom, upward ? -1 : f.y > 0 ? (speed > 1 ? 3 : 2) : 1, m);
            const end = TH.y + rows * PY - f.y;
            if ((f.busy || hold) && end + 58 < bottom) spinner(cv, t, W / 2, end + 28, 22);
            if (f.max > 0) {
                const bh = Math.max(40, view * view / (view + f.max)), bar = { x: sides(cv).r + 9, y: TH.y + (view - bh) * f.y / f.max, w: 6, h: bh };
                cv.roundRect(bar.x, bar.y, bar.w, bar.h, 3, '#ffffff4d');
                cv.scroll = { y: TH.y - 6, bar };
            }
        };

        /* ---------------- Home: what YouTube recommends to whoever is signed in ---------------- */
        const askHome = (fresh) => {
            if (fresh || Date.now() - homeAt > 25 * 60000 || Date.now() < homeAt) recs.l = []; // no new cards under a finger
            homeBusy = true; homeT = Date.now(); homeError = ''; recs.busy = false;
            c.send('home', { n: ++homeN, fresh });
        };
        c.on('home', (m) => {
            if (m.n !== homeN) return;
            homeBusy = false; homeT = Date.now();
            homeError = m.error ? clean(m.error, 'YouTube did not answer.') : '';
            if (homeError) return;
            renew(recs, m.items); homeAt = Date.now();
        });
        c.on('account', (m) => {
            const was = acc ? acc.state : '';
            acc = m; accT = Date.now();
            if (m.state !== 'in') { recs.l = []; homeAt = 0; homeError = ''; homeBusy = false; recs.busy = false; homeN++; }
            if (!begun) { begun = true; if (m.state === 'in' && !(c.p && c.p.item)) go(HOME); } // the app has just been opened
            else if (tab === HOME && m.state === 'in' && was !== 'in') askHome(false);
        });
        c.on('state', () => { // the internet came a little later
            [recs, hits].forEach((f) => { if (f.busy && Date.now() - f.t > 95000) f.busy = false; });
            if (homeBusy && Date.now() - homeT > 95000) { homeBusy = false; homeError = 'YouTube did not answer. Try again.'; }
            if (tab === HOME && acc && acc.state === 'in' && homeError && !recs.l.length && c.info.online && Date.now() - homeT > 60000) askHome(false);
        });
        const drawHome = (cv, t) => {
            if (!acc) return spinner(cv, t, W / 2, 270, 36);
            if (acc.state !== 'in') return drawSignIn(cv, t);
            const m = measure(cv), left = gridX;
            cv.text('Recommended', left, 92, 34, t.text, B);
            const x = left + 250;
            pill(cv, t, x, 54, 150, 54, 'Refresh', () => { if (!homeBusy || recs.l.length) askHome(true); }, 'refresh');
            G.button(cv, t, x + 165, 54, 150, 54, 'Sign out', () => c.send('signout'), { confirm: true });
            if (!recs.l.length) {
                if (homeError) wrap(cv, homeError, 26, 1100, 3, L).forEach((l, i) => cv.text(l, W / 2, 270 + i * 36, 26, t.warn, { align: 'center', font: 'label' }));
                else spinner(cv, t, W / 2, 290, 36);
                return undefined;
            }
            return drawFeed(cv, t, recs, m, homeBusy);
        };
        /** the thin line under a panel's heading */
        const rule = (cv, t, x, w) => { if (t.flat) cv.fillRect(x, 141, w, 1.5, t.line); };
        const drawSignIn = (cv, t) => {
            const C = { align: 'center', font: 'label' };
            if (acc.state !== 'code') {
                const why = clean(acc.why), off = !c.info.online, wait = acc.state === 'asking';
                note(cv, t, 176, 'Your recommended videos', ['Sign in to YouTube once and they show here, like in the YouTube app.', 'The sign-in stays on this car. Sign out here at any time.']);
                if (wait) { spinner(cv, t, W / 2, 330, 30); pill(cv, t, W / 2 - 80, 400, 160, 56, 'Cancel', () => c.send('signcancel'), 'signcancel'); return; }
                if (why || off) cv.text(wrap(cv, off ? "No internet. Connect the car to the phone's hotspot in MGU Store settings." : why, 24, 1300, 1, L)[0], W / 2, 290, 24, t.warn, C);
                const w = 380, S = t.sel || t.accent;
                cv.roundRect(W / 2 - w / 2, 324, w, 72, soft(t, 10), t.flat ? S : withAlpha(S, 0.85));
                cv.text(why ? 'Get a new code' : 'Sign in to YouTube', W / 2, 370, 29, '#ffffff', { align: 'center', font: 'bold' });
                cv.target(W / 2 - w / 2, 324, w, 72, () => c.send('signin'), 'signin', soft(t, 10));
                return;
            }
            G.panel(cv, t, 20, 56, 740, 440); rule(cv, t, 44, 692);
            cv.text('Scan with your phone', 44, 98, 32, t.text, B);
            cv.text('Any phone, with the camera. Google calls JattTube "YouTube on TV".', 44, 130, 21, t.dim, L);
            drawQR(cv, acc.qr, 44, 152, 324);
            [['Point the camera at the', 'code and tap the link.'], ['Sign in to Google if it asks.'], ['Check that the code there', 'is the one shown here,', 'then approve.']].forEach((q, i) => {
                const y = [196, 280, 338][i];
                cv.circle(408, y - 8, 16, '#ffffff1f');
                cv.text(String(i + 1), 408, y - 1, 20, t.text, { align: 'center', font: 'bold' });
                q.forEach((l, j) => cv.text(l, 438, y + j * 30, 24, t.text, L));
            });
            G.panel(cv, t, 780, 56, 800, 440); rule(cv, t, 804, 752);
            const cx = 1180, left = Math.max(0, Math.round((acc.left || 0) - (Date.now() - accT) / 1000));
            cv.text('Or type it in', 804, 98, 32, t.text, B);
            cv.text('On any phone or computer, open this address:', 804, 130, 21, t.dim, L);
            const at = String(acc.at || '').replace(/^https?:\/\/(www\.)?/, ''), fit = (s, size) => { while (size > 24 && cv.textWidth(s, size, B) > 740) size -= 2; return size; };
            cv.text(at, cx, 206, fit(at, 56), t.text, { align: 'center', font: 'bold', literal: true });
            cv.text('and enter this code:', cx, 252, 22, t.dim, C);
            cv.text(acc.code, cx, 334, fit(acc.code, 76), t.flat ? t.text : t.sel || t.accent, { align: 'center', font: 'bold', literal: true });
            cv.text(left > 90 ? 'Good for ' + Math.round(left / 60) + ' more minutes. The videos show by themselves.' : 'Good for ' + left + ' more seconds.', cx, 384, 21, left > 90 ? t.dim : t.warn, C);
            pill(cv, t, cx - 235, 412, 260, 60, 'Get a new code', () => c.send('signin'), 'signin');
            pill(cv, t, cx + 45, 412, 190, 60, 'Cancel', () => c.send('signcancel'), 'signcancel');
        };
        /** above the keys: how the words may go on, or the last searches while there are none */
        let hints = [], hintFor = null, hintAt = 0, hintQ = '';
        c.on('suggest', (m) => { if (m.q === query.trim()) hints = m.items || []; });
        const drawHints = (cv, t) => {
            const q = query.trim();
            if (q !== hintQ) { hintQ = q; hintAt = Date.now(); if (!q) hints = []; }
            if (c.up && hintFor !== q) { // asked once the finger rests
                if (!q || Date.now() - hintAt > 300) { hintFor = q; c.send('suggest', { q }); } else moving = true;
            }
            let x = 115;
            for (const h of hints) {
                if (h.toLowerCase() === q.toLowerCase() || !/^[\x20-\u024f]+$/.test(h)) continue; // (letters the car's font has)
                const text = wrap(cv, h, 23, 380, 1, L)[0], w = Math.max(110, Math.ceil(cv.textWidth(text, 23, L)) + 40);
                if (x + w > 1485) break;
                cv.roundRect(x, 114, w, 48, soft(t, 24), '#ffffff0d');
                cv.strokeRoundRect(x, 114, w, 48, soft(t, 24), t.flat ? 1 : 1.5, t.flat ? t.line : '#ffffff2e');
                cv.text(text, x + w / 2, 146, 23, t.text, { align: 'center', font: 'label', literal: true });
                cv.target(x, 114, w, 48, () => { query = h; search(); }, 'hint ' + h, soft(t, 24));
                x += w + 12;
            }
        };
        const drawKeys = (cv, t) => {
            drawHints(cv, t);
            const y0 = 170, ph = 68, kh = 60, type = (ch) => { if (query.length < 80) query += ch; };
            const key = (x, y, w, label, run, lit) => {
                cv.roundRect(x, y, w, kh, soft(t, 10), lit ? withAlpha(t.sel || t.accent, t.flat ? 1 : 0.85) : '#ffffff17');
                cv.text(label, x + w / 2, y + 40, 28, '#ffffff', { align: 'center', font: t.flat && label.length > 1 ? 'bold' : 'label', literal: true });
                cv.target(x, y, w, kh, run, 'key ' + label, soft(t, 10));
            };
            KEYS.forEach((row, r) => {
                const w = 128, p = 138, x0 = (W - (row.length * p - 10)) / 2;
                row.split('').forEach((ch, i) => key(x0 + i * p, y0 + r * ph, w, ch, () => type(ch)));
            });
            const y = y0 + 4 * ph;
            key(115, y, 196, 'Clear', () => { query = ''; });
            key(321, y, 196, 'Delete', () => { query = query.slice(0, -1); });
            key(527, y, 546, 'Space', () => { if (query) type(' '); });
            if (hits.l.length) key(1083, y, 146, 'Back', () => { keyboard = false; });
            const sx = hits.l.length ? 1239 : 1083;
            key(sx, y, 1485 - sx, 'Search', search, true);
        };
        const search = () => {
            const q = query.trim();
            if (!q) return;
            hintFor = null;
            keyboard = false; busy = true; busyT = Date.now(); resError = ''; restart(hits, []); hitsOf = q; part = false; sheetFor = ''; added = {};
            askSearch(++asked);
        };
        const askSearch = (n) => c.send('search', { q: query.trim(), n }); // when the player is away: asked once it is back

        c.on('results', (m) => {
            if (m.n !== asked) return;
            part = !!m.more;
            if (!busy && m.items.length <= hits.l.length) return; // the first ones come at once, the rest after
            busy = false; renew(hits, m.items); resError = m.error ? clean(m.error, 'YouTube did not answer.') : '';
        });

        const searchLate = () => { // never a spinner for ever
            if (busy && Date.now() - busyT > 95000) { busy = false; resError = 'YouTube did not answer. Try again.'; }
        };

        const ROW = 62, STEP = 70;
        const queueMax = (cv) => Math.max(0, c.queue.length * STEP - (G.pageBottom(cv) - 112));
        let qMax = 0;
        ctx.onScroll((dy) => {
            const f = feedNow();
            if (f) { // a finger; the controller goes from card to card instead
                if (!display.dragging) return false;
                const to = Math.max(0, Math.min(f.max, f.y + dy)), was = f.y;
                f.y = to; plusOn = ''; caught = false; aim = null; redraw();
                if (to !== was) upward = to < was;
                trail.push({ t: Date.now(), dy });
                if (trail.length > 40) trail.shift();
                return to !== was;
            }
            if (tab !== QUEUE) return false;
            const y = Math.max(0, Math.min(qMax, queueY + dy)), moved = y !== queueY;
            redraw();
            queueY = y;
            return moved;
        });
        const drawQueue = (cv, t) => {
            const p = c.p, S = t.sel || t.accent;
            if (!c.queue.length) { note(cv, t, 250, 'Nothing in the queue', ['Add videos from Search, or from the YouTube app on a linked phone.']); return; }
            const side = sides(cv), lx = side.l, rx = side.r;
            cv.text(c.queue.length + (c.queue.length === 1 ? ' video' : ' videos'), lx + 4, 88, 26, t.dim, L);
            pill(cv, t, rx - 180, 56, 180, 48, 'Clear all', () => { c.send('stop'); queueY = 0; }, 'clear');
            const top = 112, bottom = G.pageBottom(cv);
            qMax = queueMax(cv);
            if (queueShow) { queueShow = false; queueY = Math.max(0, (p.index - 1) * STEP); } // opens where it plays
            queueY = Math.min(queueY, qMax);
            cv.clip(lx - 10, top, rx - lx + 20, bottom - top);
            c.queue.forEach((it, i) => {
                const y = top + i * STEP - queueY, on = i === p.index;
                if (y + ROW < top || y > bottom) return;
                if (!t.flat) cv.roundRect(lx, y, rx - lx, ROW, 10, on ? withAlpha(S, 0.28) : '#ffffff0d');
                else if (on) { cv.roundRect(lx, y, rx - lx, ROW, 6, '#ffffff14'); cv.fillRect(lx, y, 4, ROW, S); }
                else if (i && i !== p.index + 1) cv.fillRect(lx, y - (STEP - ROW) / 2 - 1, rx - lx, 1.5, t.line);
                if (on) icon(cv, p.state === 'playing' ? 'play' : 'pause', lx + 36, y + ROW / 2, 12, t.text);
                else cv.text(String(i + 1), lx + 36, y + 39, 24, t.dim, { align: 'center', font: 'label' });
                cv.text(wrap(cv, titleOf(it), 25, rx - lx - 620, 1, L)[0], lx + 80, y + 40, 25, t.text, L);
                cv.text(wrap(cv, clean(it.channel), 21, 250, 1, L)[0], rx - 510, y + 39, 21, t.dim, L);
                cv.text(it.duration ? time(it.duration) : '', rx - 135, y + 39, 21, t.dim, { align: 'right', font: 'label' });
                if (y >= top && y + ROW <= bottom + 1) {
                    cv.target(lx, y, rx - lx - 120, ROW, () => { if (on && p.state !== 'error') c.send('play'); else c.send('jump', { i, id: it.id }); go(PLAYER); }, 'q' + i, soft(t, 10));
                    cv.line(rx - 70, y + 22, rx - 52, y + 40, 3, t.dim); cv.line(rx - 52, y + 22, rx - 70, y + 40, 3, t.dim);
                    cv.target(rx - 104, y, 100, ROW, () => c.send('remove', { i, id: it.id }), 'x' + i, soft(t, 10));
                }
            });
            cv.noclip();
            if (qMax > 0) {
                const h = bottom - top, bh = Math.max(40, h * h / (h + qMax)), bar = { x: rx + 9, y: top + (h - bh) * queueY / qMax, w: 6, h: bh };
                cv.roundRect(bar.x, bar.y, bar.w, bar.h, 3, '#ffffff4d');
                cv.scroll = { y: top, bar };
            }
        };

        /** the car's own bars covered too ("Hide car bars"): while a video runs and nobody touched the screen just now */
        const hiding = () => !!settings.get('hidebars') && !!c.p && (c.p.state === 'playing' || c.p.state === 'loading')
            && scrub === null && !touched();
        display.onOutside = () => { hudT = Date.now(); }; // the car's own strips were touched: they show, and the app comes back

        const wantCode = () => {
            if (codeBusy || !c.up || (code && Date.now() - codeT < 4.5 * 60000)) return;
            codeBusy = true; codeT = Date.now();
            c.send('code');
        };
        c.on('code', (m) => { codeBusy = false; code = m.code || ''; codeT = Date.now(); codeError = m.error || ''; });
        c.on('state', () => {
            if (codeBusy && Date.now() - codeT > 95000) codeBusy = false;
            if (tab === PHONE && c.info.online && Date.now() - codeT > (code ? 4.5 * 60000 : 8000)) wantCode();
        });
        // the phone's page: the player says where it answers, once asked for
        const wantPage = () => { pageT = Date.now(); c.send('page'); };
        c.on('page', (m) => { page = { urls: m.urls || [], why: m.why || '' }; pageAt = 0; });
        c.on('state', () => { if (tab === PHONE && !page.urls.length && Date.now() - pageT > 5000) wantPage(); });
        c.on('show', () => { if (tab === PHONE) go(PLAYER); }); // started from the phone: here it is
        const drawQR = (cv, url, x, y, box) => {
            if (qrOf !== url) { qrOf = url; qrCode = qr.encode(Buffer.from(url), { ecl: 'M' }); }
            const q = qrCode, sc = cv.textScale || 1, n = q.size + 8, dev = Math.max(1, Math.floor(box * sc / n)), side = dev * n / sc;
            const ox = Math.round((x + (box - side) / 2) * sc), oy = Math.round((y + (box - side) / 2) * sc), at = (o, k) => (o + k * dev) / sc;
            cv.fillRect(at(ox, 0), at(oy, 0), side, side, '#ffffff');
            for (let j = 0; j < q.size; j++) {
                for (let i = 0; i < q.size;) {
                    if (!q.get(i, j)) { i++; continue; }
                    let e = i;
                    while (e < q.size && q.get(e, j)) e++;
                    cv.fillRect(at(ox, i + 4), at(oy, j + 4), (e - i) * dev / sc, dev / sc, '#000000');
                    i = e;
                }
            }
        };
        const drawPhone = (cv, t) => {
            const phones = c.info.phones || [], off = !c.info.online, url = page.urls[pageAt % Math.max(1, page.urls.length)], wifi = /:8472\//.test(url || '');
            const C = { align: 'center', font: 'label' };
            const head = (x, title, sub) => { cv.text(title, x, 98, 32, t.text, B); cv.text(sub, x, 130, 21, t.dim, L); };
            // the phone that gives the car its internet: the code is all it takes
            G.panel(cv, t, 20, 56, 860, 440); rule(cv, t, 44, 812);
            head(44, 'Control it from your phone', 'Scan with the camera. No app needed.');
            if (url) drawQR(cv, url, 44, 152, 324);
            else {
                cv.roundRect(44, 152, 324, 324, soft(t, 12), '#ffffff0d');
                if (page.why || off) wrap(cv, off ? 'No internet' : 'Not possible right now', 26, 290, 2, B).forEach((l, i) => cv.text(l, 206, 310 + i * 32, 26, t.dim, { align: 'center', font: 'bold' }));
                else spinner(cv, t, 206, 314, 30);
            }
            if (url) {
                wrap(cv, wifi ? "On the car's Wi-Fi? Scan this to open the JattTube site." : 'Car connected to your hotspot? Scan this to open the JattTube site.', 28, 440, 3, B).forEach((l, i) => cv.text(l, 400, 186 + i * 36, 28, t.text, B));
                wrap(cv, 'It is the easy way to use the app: search with your own keyboard, paste a YouTube link, and play, skip or pause from your seat.', 23, 440, 4, L).forEach((l, i) => cv.text(l, 400, 300 + i * 31, 23, t.dim, L));
                if (page.urls.length > 1) pill(cv, t, 400, 420, 440, 52, wifi ? 'My phone gives the hotspot' : "My phone is on the car's Wi-Fi", () => { pageAt++; }, 'other');
            } else {
                const say = off || page.why ? page.why || "Connect the car to the phone's hotspot in MGU Store settings." : Date.now() - pageT > 4000 ? 'No phone network found yet. Connect the car to the phone in MGU Store settings.' : '';
                wrap(cv, say, 24, 440, 5, L).forEach((l, i) => cv.text(l, 400, 196 + i * 34, 24, off || page.why ? t.warn : t.dim, L));
            }
            // any other phone, wherever it has its internet from
            G.panel(cv, t, 900, 56, 680, 440); rule(cv, t, 924, 632);
            head(924, 'Use the YouTube app', 'For anyone in the car, on their own data. This is the TV code:');
            const cx = 1240, y = 200;
            if (off) cv.text('No internet', cx, y, 34, t.text, { align: 'center', font: 'bold' });
            else if (code) cv.text(code.replace(/(\d{3})(?=\d)/g, '$1 '), cx, y, 52, t.text, { align: 'center', font: 'bold' });
            else if (codeError && !codeBusy) wrap(cv, clean(codeError, 'YouTube did not answer.'), 22, 620, 2, L).forEach((l, i) => cv.text(l, cx, y - 16 + i * 28, 22, t.warn, C));
            else spinner(cv, t, cx, y - 14, 24);
            [['Open the YouTube app and go to Settings >', 'Watch on TV > Enter TV code.'], ['After that one time, the car shows up as BMW', 'when you tap Cast.']].forEach((q, i) => {
                const sy = 262 + i * 74;
                cv.circle(940, sy - 8, 16, '#ffffff1f');
                cv.text(String(i + 1), 940, sy - 1, 20, t.text, { align: 'center', font: 'bold' });
                q.forEach((l, k) => cv.text(l, 970, sy + k * 30, 24, t.text, L));
            });
            if (phones.length) cv.text('Linked: ' + wrap(cv, phones.map((x) => clean(x, 'Phone')).join(', '), 21, 600, 1, L)[0], cx, 410, 21, t.dim, C);
            G.button(cv, t, 1080, 428, 320, 52, 'Disconnect all phones', () => { c.send('unlink'); code = ''; codeT = 0; wantPage(); }, { confirm: true });
        };

        /* ---------------- the frame ---------------- */
        let scrubId = '';
        ctx.onTouch((phase, x, y) => {
            const s = seekRect;
            redraw();
            if (phase === 1) {
                if (!s || tab !== PLAYER || !c.p || !c.p.item || x < s.x - 12 || x > s.x + s.w + 12 || y < s.y || y > s.y + s.h) return false;
                scrub = 0; scrubId = c.p.item.id; clearTimeout(skipT); skipTo = null;
            }
            // another video since, or none: this finger is about nothing any more
            if (scrub !== null && (!s || !c.p || !c.p.item || c.p.item.id !== scrubId)) scrub = null;
            if (scrub === null) return false;
            scrub = Math.max(0, Math.min(1, (x - s.x) / s.w)) * s.d;
            hudT = Date.now();
            if (phase === 3) { const at = scrub; scrub = null; seekTo(at); }
            return true;
        });
        // one tap: the controls, or away with them; two on the left or right side: ten seconds back or on
        ctx.onTap((x) => {
            redraw();
            if (tab !== PLAYER) { // beside a card, but still on its plus
                const f = feedNow(), it = plusOn && f && f.l.find((q) => q.id === plusOn);
                plusOn = ''; caught = false;
                if (it) add(it);
                return;
            }
            const now = Date.now(), side = x < W * 0.33 ? -1 : x > W * 0.67 ? 1 : 0, d = now - tapT;
            tapT = now;
            if (side && c.p && c.p.item && ((d >= 0 && d < 380) || skipTo !== null)) skip(side * 10);
            else hudT = touched() ? 0 : now;
        });
        const plainTouch = display.onTouch;
        display.onTouch = (phase, x, y) => {
            redraw();
            if (phase === 1) {
                const f = feedNow();
                caught = !!f && Math.abs(speed) > 0.1; speed = 0; aim = null; trail = [];
                plusOn = f && !caught ? plusAt(f.l, f.y, x, y) : '';
            }
            return plainTouch(phase, x, y);
        };

        ctx.loop('MAIN', 20, async () => {
            if (scrub !== null && !(c.p && c.p.item && c.p.item.id === scrubId)) scrub = null;
            if (c.up && height() !== pushed) push();
            glide();
            const p = c.p, playing = !!(p && p.item), full = tab === PLAYER && playing && display.own() && !display.sheet;
            display.fullscreen(full, full && hiding());
            // a video with nothing over it: the renderer shows each new picture by itself, there is little to say
            const calm = full && display.active('MAIN') && c.p.state === 'playing' && c.p.picture && scrub === null && skipTo === null && !touched() && !quietT && !clean(c.info.quiet) && !(knob && Date.now() - knob.t < 2600);
            const look = calm ? [settings.get('size'), c.p.item.id, c.p.w, c.p.h, hiding()].join() : '';
            if (calm && look === calmOf && Date.now() - calmT < 400) return undefined;
            const other = look !== calmOf;
            calmOf = look; calmT = Date.now();
            // any other page: at once when something changed, 30 times a second while something turns on it, else seldom
            const now = Date.now(), gap = now - drawnT, on = display.active('MAIN');
            if (on && display.place === placeWas && !dirty && !calm && !other && gap >= 0 && gap < (moving || (knob && now - knob.t < 2600) ? 30 : 125)) return undefined;
            dirty = false; moving = false; drawnT = now; placeWas = on ? display.place : null;
            const cv = ctx.canvas(W, H), t = ctx.theme();
            if (tab !== PLAYER) seekRect = null;
            if (full && cv.place) { drawVideo(cv, t); drawKnob(cv, t); return ui.image('MAIN_GFX', cv); }
            cv.clear(t.bg);
            G.frame(cv, t, TABS, tab, []);
            if (!display.own()) note(cv, t, 250, 'JattTube needs the GPU renderer', ['Install the Renderer in the MGU Store, then restart the head unit.']);
            else if (!c.up) {
                if (Date.now() - c.downT > 4000) note(cv, t, 250, 'The player is not running', ['Restart the head unit once after installing JattTube.']);
                else spinner(cv, t, W / 2, 270, 36);
            } else if (tab === HOME) drawHome(cv, t);
            else if (tab === SEARCH) drawSearch(cv, t);
            else if (tab === QUEUE) drawQueue(cv, t);
            else if (tab === PHONE) drawPhone(cv, t);
            else if (playing) drawSound(cv, t);
            else {
                seekRect = null;
                drawHero(cv);
                const last = c.info.last, x = last ? 220 : W / 2 - 320; // what was watched last, also after the car was off
                if (last) pill(cv, t, x, 388, 490, 64, wrap(cv, 'Last played: ' + titleOf(last), 26, 450, 1, L)[0], () => c.send('resume'), 'resume');
                pill(cv, t, last ? x + 520 : x, 388, 305, 64, 'Search YouTube', () => go(SEARCH));
                pill(cv, t, last ? x + 855 : x + 335, 388, 305, 64, 'Scan with your phone', () => go(PHONE));
                cv.text('JattTube ' + (ctx.spec.version || ''), 1560, 508, 16, t.dim, { align: 'right', font: 'label', literal: true });
                if (!c.info.online) cv.text("No internet. Connect the car to the phone's hotspot in MGU Store settings.", W / 2, 488, 22, t.warn, { align: 'center', font: 'label' });
            }
            drawKnob(cv, t);
            return ui.image('MAIN_GFX', cv);
        });

        /* ---------------- rows of our own in Settings ---------------- */
        ctx.settingsRow({
            label: 'About JattTube',
            value: 'Version ' + (ctx.spec.version || '0.3.13'),
            open: () => cardSheet({
                title: 'About JattTube',
                heading: 'JattTube was made by KKJatt',
                subtitle: 'USA Hummer H2 Edition  ·  Full-screen passenger YouTube for BMW MGU',
                rows: [['CREATOR', 'KKJatt'], ['APP', 'JattTube'], ['VERSION', ctx.spec.version || '0.3.13']],
                note: 'JattTube was made by KKJatt. Works parked or in motion with phone remote support.',
                actions: [],
            }),
        });

        // what helps when something does not work: one row in Settings
        const helps = [];
        ctx.settingsRow({
            label: 'Help', value: () => (c.info.online === false ? 'no internet' : ''),
            open: () => listSheet({ schema: [] }, 'Help', { inner: true, extra: () => helps }),
        });

        /** a page of lines the player sends, newest text last asked for */
        const reportRow = (label, op, value) => {
            let report = '';
            c.on(op, (m) => { report = m.text; });
            helps.push({
                label, value,
                open: () => {
                    report = ''; c.send(op);
                    let y = 0;
                    return {
                        title: label,
                        draw(r, t) {
                            r.clear(t.bg);
                            const lines = [];
                            (report || (c.up ? 'Checking...' : 'The player is not running. Restart the head unit.')).split('\n')
                                .forEach((l) => wrap(r, clean(l, l), 21, 1500, 3, L).forEach((q) => lines.push([q, /^FAILED/.test(l)])));
                            y = Math.max(0, Math.min(y, Math.max(0, lines.length - 13)));
                            r.text(label, 44, 90, 32, t.text, B);
                            lines.slice(y, y + 13).forEach((l, i) => r.text(l[0], 44, 140 + i * 29, 21, l[1] ? t.warn : t.text, L));
                            return [];
                        },
                        move(d) { y += d; }, scroll(dy) { y += dy > 0 ? 1 : -1; }, press: () => 'close', back: () => 'close',
                    };
                },
            });
        };
        reportRow('Connection check', 'netcheck', () => (c.info.online ? 'online' : 'no internet'));
        reportRow('Sound check', 'soundcheck', () => (c.info.sound ? 'playing' : c.info.quiet ? 'no sound: tap to see why' : 'nothing playing'));
        let updating = '';
        c.on('updated', (m) => { updating = m.error ? 'Failed: ' + clean(m.error) : ''; if (m.engine) c.engine = m.engine; });
        helps.push({
            label: 'Update YouTube support', value: () => updating || c.engine || '',
            open: () => {
                if (updating !== 'Updating') { updating = 'Updating'; c.send('update'); }
                return {
                    title: 'Update YouTube support',
                    draw(r, t) {
                        r.clear(t.bg);
                        const done = updating !== 'Updating';
                        note(r, t, 240, done ? (updating ? 'The update did not work' : 'Up to date') : 'Updating', [updating && done ? updating : 'Version ' + c.engine, 'JattTube also does this by itself, once a day']);
                        return [];
                    },
                    move() {}, press: () => 'close', back: () => 'close',
                };
            },
        });
        log.info('started');
    },
});
