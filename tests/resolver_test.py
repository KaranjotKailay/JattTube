"""The YouTube worker's second try, with a stand-in for yt-dlp (no YouTube).  python3 tests/resolver_test.py"""
import json, os, subprocess, sys, tempfile

FAKE = '''
import json, os
class utils:
    class YoutubeDLError(Exception): pass
class YoutubeDL:
    def __init__(self, o): self.o = o
    def __enter__(self): return self
    def __exit__(self, *a): pass
    def extract_info(self, url, download):
        if self.o.get('extract_flat'):
            with open(os.environ['CALLS'], 'a') as f: f.write(url + '\\n')
            if 'list=RDnomixnomix0' in url: raise utils.YoutubeDLError('no mix')
            return {'entries': [{'id': 'plainvideo0'}, {'id': 'mixmixmix01'}, {'id': 'notavideo'}]}
        if os.environ.get('ARGS'): open(os.environ['ARGS'], 'w').write(json.dumps(self.o.get('extractor_args', {}).get('youtube', {})))
        clients = self.o.get('extractor_args', {}).get('youtube', {}).get('player_client')
        with open(os.environ['CALLS'], 'a') as f: f.write(json.dumps(clients) + '\\n')
        e = {'botbotbot00': None, 'allbotbot00': 1, 'private0000': 2}.get(url[-11:], 0)
        if e == 2: raise utils.YoutubeDLError('ERROR: [youtube] private0000: Private video')
        if e == 1 or (e is None and clients != ['ios_producer']): raise utils.YoutubeDLError("ERROR: [youtube] x: Sign in to confirm you\\u2019re not a bot. Use --cookies")
        return {'id': url[-11:], 'title': 'T', 'duration': 5, 'url': 'https://v', 'vcodec': 'avc1', 'acodec': 'mp4a'}
'''
here = os.path.dirname(os.path.abspath(__file__))
with tempfile.TemporaryDirectory() as d:
    os.mkdir(d + '/yt_dlp')
    open(d + '/yt_dlp/__init__.py', 'w').write(FAKE)
    open(d + '/yt_dlp/version.py', 'w').write("__version__ = '1'")

    def ask(vid, op='resolve', again=0, **more):
        calls = d + '/calls'
        open(calls, 'w').close()
        r = subprocess.run([sys.executable, here + '/../native/tubed/py/resolver.py'], input=json.dumps({'op': op, 'id': vid, 'try': again, 'q': 'Channel', 'n_': 1, **more}) + '\n',
                           env=dict(os.environ, PYTHONPATH=d, CALLS=calls, ARGS=d + '/args'), capture_output=True, text=True, check=True)
        return json.loads(r.stdout), len(open(calls).readlines())

    a, n = ask('plainvideo0'); assert a['ok'] and n == 1, (a, n)
    a, n = ask('botbotbot00'); assert a['ok'] and n == 2 and a['video']['url'] == 'https://v', (a, n)
    a, n = ask('botbotbot00', again=1); assert a['ok'] and n == 1, (a, n)   # asked again: the next one first
    a, n = ask('allbotbot00'); assert not a['ok'] and n == 3 and 'sign in' in a['error'], (a, n)
    a, n = ask('private0000'); assert not a['ok'] and n == 1 and 'private' in a['error'], (a, n)
    # with a visitor: the streams alone are asked for, and yt-dlp's own choice goes its own way
    a, n = ask('plainvideo0', visitor='V1'); g = json.load(open(d + '/args')); assert a['ok'] and g['visitor_data'] == ['V1'] and 'webpage' in g['player_skip'], g
    a, n = ask('plainvideo0'); g = json.load(open(d + '/args')); assert a['ok'] and 'visitor_data' not in g and 'player_skip' not in g, g
    a, n = ask('allbotbot00', visitor='V1'); g = json.load(open(d + '/args')); assert not a['ok'] and n == 3 and not g, g
    a, n = ask('plainvideo0', 'related'); assert [i['id'] for i in a['items']] == ['plainvideo0', 'mixmixmix01'] and n == 1, (a, n)
    a, n = ask('nomixnomix0', 'related'); assert a['ok'] and a['items'] and n == 2, (a, n)
# which streams: with the real yt-dlp that is shipped
import glob, importlib.util, io
sys.path[:0] = glob.glob(here + '/../native/tool/engine/yt_dlp-*.whl')
import yt_dlp
sys.stdin = io.StringIO('')     # it answers lines from there until they end
spec = importlib.util.spec_from_file_location('resolver', here + '/../native/tubed/py/resolver.py')
R = importlib.util.module_from_spec(spec); spec.loader.exec_module(R)


def picks(fps, most):
    fs = [{'format_id': 'a', 'ext': 'm4a', 'acodec': 'mp4a.40.2', 'vcodec': 'none', 'protocol': 'https', 'url': 'https://a', 'abr': 128, 'tbr': 128}]
    for h, t in ((144, 90), (240, 200), (360, 500), (480, 900), (720, 2200), (1080, 4300)):
        for c, x in (('avc1.64', 1), ('vp9', 0.7)):
            fs.append({'format_id': '%s%d' % (c[:3], h), 'ext': 'mp4' if x == 1 else 'webm', 'acodec': 'none', 'vcodec': c, 'protocol': 'https', 'url': 'https://%s%d' % (c, h),
                       'height': h, 'width': h * 16 // 9, 'fps': fps if h >= 720 else 30, 'tbr': t * x, 'vbr': t * x})
    with yt_dlp.YoutubeDL({'quiet': True, 'format': R.formats(most), 'simulate': True}) as y:
        i = y.process_ie_result({'id': 'x', 'title': 't', 'extractor': 'x', 'extractor_key': 'X', 'formats': fs}, download=False)
    v = i['requested_formats'][0]
    return v['format_id'], [(q['h'], q['format']) for q in R.lower(i, v)]


for fps in (30, 60):
    p, l = picks(fps, 1080); assert p == 'avc1080' and [h for h, _ in l] == [720, 480, 360, 240, 144] and all(f.startswith('avc') for _, f in l), (fps, p, l)
    p, l = picks(fps, 480); assert p == 'avc480' and l[0][0] == 360, (fps, p, l)
print('resolver: 14 checks passed')
