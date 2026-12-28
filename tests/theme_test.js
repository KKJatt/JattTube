'use strict';
/**
 * theme_test.js - Fiona, the default look, on both screens: what a car saved before it, the choices kept, its letters, and
 * that every page has the same things to press in the same places as in M Tricolour.
 *   node tests/theme_test.js (after kit/tools/build.py kk_tube)
 */
const assert = require('assert'), net = require('net'), fs = require('fs'), os = require('os'), path = require('path');
const dist = path.join(__dirname, '..', 'dist', 'kk_tube'), kit = path.join(dist, 'source', 'javascript', 'kit');
if (!process.argv[2]) { // one process for each screen: iDrive 8 and iDrive 7
    for (const size of ['2880x960', '1920x720']) require('child_process').execFileSync(process.execPath, [__filename, size], { stdio: 'inherit' });
    process.exit(0);
}
const tmp = fs.mkdtempSync(path.join(os.tmpdir(), 'kktheme-'));
process.env.MGU_RENDERD_SCREEN = process.argv[2];
process.env.MGU_RENDERD_FILE = path.join(tmp, 'stream');
process.env.KK_TUBED_SOCKET = path.join(tmp, 's.sock');
let sock = null, n = 0; const got = [], errors = [];
const ok = (c, m) => { n++; assert(c, m); };
const say = (m) => sock.write(JSON.stringify(m) + '\n'), last = (op) => got.filter((m) => m.op === op).pop();
net.createServer((s) => { sock = s; s.setEncoding('utf8'); let b = ''; s.on('data', (d) => { b += d; const l = b.split('\n'); b = l.pop(); l.forEach((x) => got.push(JSON.parse(x))); }); }).listen(process.env.KK_TUBED_SOCKET);
const { headUnit } = require('../kit/tools/hu-stub');
const wait = (ms) => new Promise((r) => setTimeout(r, ms));
const quiet = { info() {}, debug() {}, warn() {}, error(...a) { errors.push(a); } };

// a car that saved another theme before: Fiona once, and what is picked after that stays
{
    const dir = path.join(tmp, 'saved'); fs.mkdirSync(dir);
    const file = path.join(dir, 'settings.json'), open = () => headUnit(dist, { dataDir: dir, log: quiet, image: () => Promise.resolve() }).settings;
    fs.writeFileSync(file, JSON.stringify({ theme: 'amber', _themeV: 2, size: 'fit', _reset_size: 1, quality: '720', _reset_quality: 1, hidebars: false, _reset_hidebars: 1 }));
    const s = open(); ok(s.get('theme') === 'fiona', 'an update shows Fiona'); ok(s.get('size') === 'fit' && s.get('quality') === '720' && s.get('hidebars') === false, 'and leaves the other settings');
    s.set('quality', '1080p', 'user'); ok(open().get('quality') === '1080p', '1080p can be chosen');
    fs.writeFileSync(file, JSON.stringify(Object.assign(JSON.parse(fs.readFileSync(file, 'utf8')), { quality: '1080' }))); ok(open().get('quality') === 'auto', 'the old default is Automatic now');
    s.set('theme', 'ice', 'user'); ok(open().get('theme') === 'ice', 'a pick after that stays');
}
const themes = require(path.join(kit, 'themes')), fonts = require(path.join(kit, 'fonts'));
{
    const row = JSON.parse(fs.readFileSync(path.join(kit, 'app-spec.json'), 'utf8')).settings.find((s) => s.key === 'theme');
    ok(row.default === 'fiona' && row.options.map((o) => o[0]).join() === 'fiona,m_red,m_tricolour,ice,amber', 'Fiona first, the others kept');
    ok(themes.theme('gone').name === 'Fiona', 'an unknown one is Fiona');
    const f = themes.THEMES.fiona; Object.keys(themes.THEMES.m_red).forEach((k) => ok(f[k] !== undefined, 'Fiona has ' + k));
    themes.theme('fiona'); const own = fonts.get('label', 24, 'a').family;
    ok(own === 'barlow_label' && fonts.get('bold', 24, 'a').family === 'barlow_bold', "M Power's letters");
    ok(fonts.get('label', 24, '5 \u20ac').family === 'label', 'a character they lack: the kit\'s'); ok(fonts.get('hmi', 40, 'a').family === 'label', "the car's bar is measured as before");
    themes.theme('m_red'); ok(fonts.get('label', 24, 'a').family === 'label', 'the others keep theirs');
}

const hu = headUnit(dist, { dataDir: tmp, fresh: true, log: quiet, image: () => Promise.resolve() });
const item = { id: 'abcdefghijk', title: 'A long drive', channel: 'C', duration: 300 }, vids = Array.from({ length: 28 }, (_, i) => Object.assign({}, item, { id: 'vid' + (10000000 + i) }));
const state = (p, more) => say(Object.assign({ ev: 'state', p: Object.assign({ state: 'paused', item, index: 1, count: 4, pos: 10, duration: 300, volume: 80, picture: true, parked: true, w: 1280, h: 720 }, p), link: 'up', phones: [], online: true }, more));
const draw = async () => { await wait(20); for (let i = 0; i < 4; i++) { await hu.loopFn(); await wait(40); } };
const places = () => (hu.display.sheet ? hu.display.sheetTargets.map((q) => [q.x, q.y, q.w, q.h]) : hu.display.pageTargets.map((q) => [q.key, q.x, q.y, q.w, q.h])).map((q) => q.map((v) => (typeof v === 'number' ? Math.round(v) : v)).join(':'));
const tap = async (key) => { const q = hu.display.pageTargets.find((x) => x.key === key); assert(q, 'no ' + key); hu.display._touch(1, q.x + q.w / 2, q.y + q.h * 0.8); hu.display._touch(3, q.x + q.w / 2, q.y + q.h * 0.8); await draw(); };
const idle = { state: 'idle', item: null, index: -1, count: 0 };
const PAGES = {
    async start() { state(idle, { last: item }); hu.display.onTab(1); },
    async video() { state(); hu.display.onTab(1); },
    async signin() { state(idle); say({ ev: 'account', state: 'out', why: '' }); hu.display.onTab(0); },
    async code() { say({ ev: 'account', state: 'code', code: 'ABC-DEF', at: 'https://www.google.com/device', qr: 'https://www.google.com/device', left: 900 }); hu.display.onTab(0); },
    async home() { say({ ev: 'account', state: 'in', why: '' }); hu.display.onTab(0); await wait(40); say({ ev: 'home', n: last('home').n, items: vids }); },
    async keys() { hu.display.onTab(2); await draw(); if (hu.display.pageTargets.some((q) => q.key === 'new')) await tap('new'); },
    async results() { await PAGES.keys(); await draw(); await tap('key a'); await tap('key Search'); say({ ev: 'results', n: last('search').n, q: 'a', items: vids }); },
    async queue() { say({ ev: 'queue', items: vids.slice(0, 20) }); state(); hu.display.onTab(3); },
    async phone() { hu.display.onTab(4); say({ ev: 'page', urls: ['http://192.168.43.7:8470/#0', 'http://172.16.222.97:8472/#0'], why: '' }); say({ ev: 'code', code: '123456789012' }); },
    async settings() { hu.display.openSheet(require('../kit/runtime/sheet').listSheet(hu.ctx.settings, 'Settings', { version: '1', extra: () => hu.settingsRows })); },
};
hu.start();
(async () => {
    for (let i = 0; i < 40 && !sock; i++) await wait(50);
    ok(hu.ctx.theme().name === 'Fiona', 'a fresh install: Fiona');
    await draw(); ok(last('set').height === (process.argv[2] === '1920x720' ? 720 : 1080), 'as many lines as the screen has: ' + last('set').height);
    for (const p of Object.keys(PAGES)) {
        const seen = {};
        for (const id of themes.ids()) {
            hu.ctx.settings.set('theme', id); await PAGES[p](); await draw(); seen[id] = places();
            if (hu.display.sheet) hu.display.closeSheet();
        }
        ok(seen.fiona.length > 0, p + ' has something to press');
        // (a question mark stands after its setting's name, as wide as its letters: not compared)
        const same = (l) => (p === 'settings' ? l.filter((q) => !/:64:\d+$/.test(q)) : l);
        themes.ids().forEach((id) => { n++; assert.deepStrictEqual(same(seen[id]), same(seen.m_tricolour), p + ' in ' + id); });
    }
    ok(errors.length === 0, 'errors: ' + errors.join());
    console.log('theme ' + process.argv[2] + ': ' + n + ' checks passed'); process.exit(0);
})().catch((e) => { console.error(e); process.exit(1); });
