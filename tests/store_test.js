'use strict';
/**
 * store_test.js - this repository as the Store reads it, with the Store's own code: the catalog of its two parts, the
 * player packed, the app built in a copy holding only the files the entry names.
 *   node tests/store_test.js <mgu-store checkout> <folder for the packages>
 */
const assert = require('assert'), fs = require('fs'), path = require('path');
const root = path.join(__dirname, '..'), store = process.argv[2], out = process.argv[3];
const S = require(path.join(store, 'native/mgu-updater/js/sources.js'));
const git = require('child_process').execFileSync('git', ['ls-files', '-co', '--exclude-standard'], { cwd: root }).toString().trim().split('\n');
const missing = (p) => Object.assign(new Error(p + ' is missing'), { missing: true });
const read = (p) => (git.indexOf(p) >= 0 ? Promise.resolve(fs.readFileSync(path.join(root, p))) : Promise.reject(missing(p)));
const list = (p) => Promise.resolve(Array.from(new Set(git.filter((f) => f.startsWith(p + '/') && f.slice(p.length + 1).indexOf('/') > 0).map((f) => f.slice(p.length + 1).split('/')[0]))));
S.repoCatalog(read, 'a'.repeat(40), 'aaaaaaa', list, () => Promise.resolve(null)).then((r) => {
    assert.deepStrictEqual(r.skipped || [], []);
    r.components.forEach((c) => console.log(c.id, c.version, c.kind, JSON.stringify(c.mguHmi), 'requires', JSON.stringify(c.requires), 'needs', JSON.stringify(c.mguNeeds)));
    const tool = r.components.find((c) => c.id === 'kk-tubed'), app = r.components.find((c) => c.id === 'kk_tube');
    assert(tool && app);
    const files = git.filter((f) => f.startsWith(tool.path + '/')).map((f) => ({ name: f.slice(tool.path.length + 1), data: fs.readFileSync(path.join(root, f)), mode: fs.statSync(path.join(root, f)).mode }));
    // the copy the app is built in
    const paths = S.buildPaths(app), copy = path.join(out, 'copy');
    git.filter((f) => paths.some((p) => f === p || f.startsWith(p + '/'))).forEach((f) => { const to = path.join(copy, f); fs.mkdirSync(path.dirname(to), { recursive: true }); fs.copyFileSync(path.join(root, f), to); });
    return Promise.resolve(S.packComponent(tool, files)).then((b) => { const data = b.data || b; fs.writeFileSync(path.join(out, 'kk-tubed.tgz'), data); console.log('player packed:', (data.length / 1048576).toFixed(1), 'MB'); });
}).catch((e) => { console.error(e); process.exit(1); });
