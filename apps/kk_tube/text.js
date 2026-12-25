'use strict';
/** text.js - video titles for the kit's fonts, and times. */
const fonts = require('./kit/fonts');

const SAME = { '\u2018': "'", '\u2019': "'", '\u201c': '"', '\u201d': '"', '\u2013': '-', '\u2014': '-', '\u2026': '...', '\u2022': '\u00b7', '\u00a0': ' ',
    '\uff5c': '|', '\u00d8': 'O', '\u00f8': 'o', '\u0141': 'L', '\u0142': 'l', '\u00c6': 'AE', '\u00e6': 'ae', '\u0153': 'oe' };
let glyphs = null;

/** s in characters the fonts have: accents dropped, emoji and other scripts left out. `other` when nothing readable is left. */
function clean(s, other) {
    if (!glyphs) glyphs = fonts.get('label', 24, 'a').glyphs;
    let out = '';
    for (const ch of String(s || '')) {
        if (glyphs[ch.codePointAt(0)] && ch !== '|') { out += ch; continue; }
        const x = SAME[ch] || (ch === '|' ? '-' : ch.normalize('NFD').replace(/[\u0300-\u036f]/g, ''));
        for (const c of x) if (glyphs[c.codePointAt(0)]) out += c;
    }
    out = out.replace(/\s+/g, ' ').replace(/\(\s*\)|\[\s*\]/g, '').trim();
    return /[A-Za-z0-9].*[A-Za-z0-9]/.test(out) ? out : other || '';
}

function time(s) {
    s = Math.max(0, Math.floor(s || 0));
    const h = Math.floor(s / 3600), m = Math.floor(s / 60) % 60, x = s % 60;
    return (h ? h + ':' + (m < 10 ? '0' : '') : '') + m + ':' + (x < 10 ? '0' : '') + x;
}

/** s in up to n lines of w px; the last one cut with an ellipsis. */
function wrap(cv, s, size, w, n, opt) {
    const words = s.split(' '), lines = [''];
    for (let i = 0; i < words.length; i++) {
        const cur = lines[lines.length - 1], next = cur ? cur + ' ' + words[i] : words[i];
        if (!cur || cv.textWidth(next, size, opt) <= w) lines[lines.length - 1] = next;
        else if (lines.length < n) lines.push(words[i]);
        else { lines[lines.length - 1] = cur + ' ' + words.slice(i).join(' '); break; }
    }
    return lines.map((l) => {
        if (cv.textWidth(l, size, opt) <= w) return l;
        while (l.length > 1 && cv.textWidth(l + '...', size, opt) > w) l = l.slice(0, -1);
        return l.trim() + '...';
    });
}

module.exports = { clean, time, wrap };
