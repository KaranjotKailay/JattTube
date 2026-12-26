"""JattTube's YouTube worker: one JSON request per line in, one JSON answer per line out.

kk-tubed starts it with PYTHONPATH set to the yt-dlp and yt-dlp-ejs wheels and keeps it running, as importing
yt-dlp takes seconds on the head unit. Requests: version, resolve (a video's streams), search, list (a playlist), related (what to
play next).
"""
import json
import re
import ssl
import sys
import time

out = sys.stdout
sys.stdout = sys.stderr                      # nothing yt-dlp prints may reach the answers

import yt_dlp                                # noqa: E402
from yt_dlp.version import __version__       # noqa: E402

# The head unit's clock can be weeks behind, and years early in a start: every certificate then looks not yet valid. A clock
# before this file's day is wrong for sure; only then the dates are left out. The authority and the name still count.
BUILT = 1798156800                           # 2026-12-25; as in trust.go
NO_CHECK_TIME = 0x200000                     # OpenSSL's X509_V_FLAG_NO_CHECK_TIME


def _dates(wrap):
    def wrapped(self, *a, **k):
        if time.time() < BUILT and self.verify_mode != ssl.CERT_NONE:
            self.verify_flags |= NO_CHECK_TIME
        return wrap(self, *a, **k)
    return wrapped


ssl.SSLContext.wrap_socket = _dates(ssl.SSLContext.wrap_socket)
ssl.SSLContext.wrap_bio = _dates(ssl.SSLContext.wrap_bio)

VIDEO_ID = re.compile(r'^[0-9A-Za-z_-]{11}$')


class Quiet:
    def debug(self, m): pass
    def info(self, m): pass
    def warning(self, m): print('yt-dlp: ' + str(m)[:300], file=sys.stderr, flush=True)
    def error(self, m): print('yt-dlp: ' + str(m)[:300], file=sys.stderr, flush=True)


def options(req, **more):
    o = {
        'quiet': True, 'no_warnings': False, 'logger': Quiet(), 'noplaylist': True, 'skip_download': True,
        'socket_timeout': 15, 'retries': 2, 'extractor_retries': 1, 'cachedir': req.get('cache') or False,
        'ignoreconfig': True, 'color': 'never',
    }
    if req.get('proxy'):
        o['proxy'] = req['proxy']
    if req.get('qjs'):
        o['js_runtimes'] = {'quickjs': {'path': req['qjs']}}
    o.update(more)
    return o


def item(e):
    return {'id': e.get('id') or '', 'title': e.get('title') or '', 'channel': e.get('channel') or e.get('uploader') or '',
            'duration': e.get('duration') or 0, 'live': e.get('live_status') in ('is_live', 'is_upcoming')}


def stream(f):
    return {'url': f['url'], 'headers': f.get('http_headers') or {}, 'size': f.get('filesize') or 0,
            'w': f.get('width') or 0, 'h': f.get('height') or 0, 'fps': f.get('fps') or 0,
            'vcodec': f.get('vcodec') or 'none', 'acodec': f.get('acodec') or 'none',
            'rate': f.get('tbr') or f.get('vbr') or 0, 'format': str(f.get('format_id') or '')}


def lower(i, vid):
    """The same picture in smaller sizes, for a slow connection: H.264, one a height, the best first."""
    best = {}
    key = lambda f: ((f.get('fps') or 30) <= 30, f.get('tbr') or 0)
    for f in i.get('formats') or []:
        h = f.get('height') or 0
        if (h and 140 <= h < (vid.get('height') or 0) and str(f.get('vcodec') or '').startswith('avc1') and f.get('url')
                and (f.get('acodec') or 'none') == 'none' and f.get('protocol') == 'https'
                and (h not in best or key(f) > key(best[h]))):
            best[h] = f
    return [stream(best[h]) for h in sorted(best, reverse=True)]


def formats(h):
    v = 'bv[protocol=https][height<=%d]' % h    # with 60 pictures a second too: those videos have no other above 480p
    a = 'ba[protocol=https][ext=m4a]'
    # H.264 first: the cheapest to decode on the head unit; then VP9; then the one 360p file with both
    return '/'.join([v + '[vcodec^=avc1]+' + a, v + '[vcodec^=vp9]+' + a, v + '[vcodec^=avc1]+ba[protocol=https]',
                     'b[protocol=https][ext=mp4]'])


# In this order. The first two need no account, no extra token and no JavaScript, and come in H.264 and AAC. With a
# visitor (innertube.go) they are asked for the streams alone: one short request, without the video's web page, which is
# what takes long and what YouTube answers with "sign in" on connections it distrusts (phone hotspots). None is yt-dlp's
# own choice, the slowest.
CLIENTS = [['visionos'], ['ios_producer'], None]
FINAL = re.compile(r'private video|proxy|timed out|resolve host|name resolution|unreachable|connection (?:refused|reset|aborted)', re.I)


def info(req):
    err = None
    k = int(req.get('try') or 0) % len(CLIENTS)   # asked again: another one first
    for clients in CLIENTS[k:] + CLIENTS[:k]:
        args = {'player_client': clients, 'skip': ['hls', 'dash', 'translated_subs']} if clients else {}
        if clients and req.get('visitor'):
            args.update(player_skip=['webpage', 'configs', 'js', 'initial_data'], visitor_data=[req['visitor']])
        more = {'extractor_args': {'youtube': args}} if clients else {}
        try:
            with yt_dlp.YoutubeDL(options(req, format=formats(int(req.get('height') or 720)), **more)) as y:
                return y.extract_info('https://www.youtube.com/watch?v=' + req['id'], download=False)
        except yt_dlp.utils.YoutubeDLError as e:
            if err is None or clients is None:   # yt-dlp's own choice says best what is wrong
                err = e
            if FINAL.search(str(e)):
                break
    raise err


def resolve(req):
    if not VIDEO_ID.match(req.get('id') or ''):
        raise ValueError('not a video id')
    i = info(req)
    a = item(i)
    if i.get('is_live') or i.get('live_status') == 'is_upcoming':
        raise ValueError('Live streams are not supported')
    fs = i.get('requested_formats') or [i]
    vid = next((f for f in fs if (f.get('vcodec') or 'none') != 'none'), None)
    aud = next((f for f in fs if (f.get('acodec') or 'none') != 'none'), None)
    if not vid and not aud:
        raise ValueError('no stream this player can use')
    a['video'] = stream(vid) if vid else None
    a['audio'] = stream(aud) if aud else None
    a['lower'] = lower(i, vid) if vid and vid is not aud else []
    return a


def flat(req, url, n):
    with yt_dlp.YoutubeDL(options(req, extract_flat='in_playlist', noplaylist=False, playlistend=n)) as y:
        i = y.extract_info(url, download=False)
    return {'items': [item(e) for e in i.get('entries') or [] if e and VIDEO_ID.match(e.get('id') or '')][:n]}


def search(req):
    q = str(req.get('q') or '').strip()[:200]
    n = max(1, min(30, int(req.get('n') or 28)))
    m = re.search(r'(?:v=|youtu\.be/|shorts/|embed/)([0-9A-Za-z_-]{11})', q)
    if m:                                    # a link typed in: that video
        return {'items': [{'id': m.group(1), 'title': '', 'channel': '', 'duration': 0, 'live': False}]}
    return flat(req, 'ytsearch%d:%s' % (n, q), n)


def playlist(req):
    pid = str(req.get('list') or '')
    if not re.match(r'^[0-9A-Za-z_-]{2,64}$', pid):
        raise ValueError('not a playlist id')
    return flat(req, 'https://www.youtube.com/playlist?list=' + pid, 100)


def related(req):
    """What to play after a video: YouTube's mix for it, else more from its channel."""
    vid = str(req.get('id') or '')
    if not VIDEO_ID.match(vid):
        raise ValueError('not a video id')
    try:
        a = flat(req, 'https://www.youtube.com/watch?v=%s&list=RD%s' % (vid, vid), 25)
    except yt_dlp.utils.YoutubeDLError as e:
        print('mix: ' + str(e)[:200], file=sys.stderr, flush=True)
        a = {'items': []}
    if not any(i['id'] != vid for i in a['items']):
        a = flat(req, 'ytsearch25:' + str(req.get('q') or vid)[:200], 25)
    return a


OPS = {'version': lambda r: {'version': __version__}, 'resolve': resolve, 'search': search, 'list': playlist,
       'related': related}


PLAIN = [
    (r'not a bot|confirm you.re', 'YouTube asks this connection to sign in. Try again later or on another network'),
    (r'confirm your age|age.restrict', 'This video needs a signed-in account'),
    (r'certificate', 'YouTube\'s certificate was refused. Check the car\'s date and time, or try another network'),
    (r'private video', 'This video is private'),
    (r'HTTP Error 429', 'YouTube is refusing this connection for now. Try again later'),
    (r'proxy|timed out|resolve host|name resolution|unreachable|connection (?:refused|reset|aborted)|download (?:web|api )page', 'YouTube cannot be reached. Check the internet connection'),
    (r'nsig|signature|player response|js runtime|format is not available', 'YouTube changed something. Use Update YouTube support in Settings'),
]


def clean(e):
    s = re.sub(r'\x1b\[[0-9;]*m', '', str(e))
    s = re.sub(r'^ERROR:\s*', '', s)
    s = re.sub(r'^\[[^\]]+\]\s*(?:[0-9A-Za-z_-]{11}:\s*)?', '', s)
    for pattern, say in PLAIN:
        if re.search(pattern, s, re.I):
            return say
    return (s.split('\n')[0].split('. Use --')[0] or e.__class__.__name__)[:200]


for line in sys.stdin:
    try:
        r = json.loads(line)
    except ValueError:
        continue
    try:
        a = OPS[r.get('op')](r)
        a['ok'] = True
    except Exception as e:                   # every failure is an answer: the worker stays up
        a = {'ok': False, 'error': clean(e)}
    a['n'] = r.get('n_')
    out.write(json.dumps(a) + '\n')
    out.flush()
