"""Stands in for py/resolver.py: made-up videos from a folder of local clips (tests and screenshots, no YouTube)."""
import json, os, sys
WEB = os.environ.get('KK_WEB') or open(os.path.join(os.path.dirname(os.path.abspath(__file__)), 'web.txt')).read().strip()
HITS = [('Mountain pass at sunrise, onboard drive', 'Alpine Roads', 754), ('How a straight six works, explained slowly', 'Garage Notes', 1123),
        ('Relaxing rain for a long charge stop', 'Quiet Rooms', 3600), ('Weekend trip packing list', 'Two Bags', 512),
        ('Building a desk from one sheet of plywood', 'Bench Day', 1398), ('The best coffee stops on the coast road', 'Slow Miles', 845),
        ('Synthwave mix for night drives', 'Neon Tapes', 4210), ('Learning to parallel park in ten minutes', 'Easy Lessons', 604),
        ('Why bridges hum in the wind', 'Small Physics', 731), ('Pasta in the time the water boils', 'One Pan', 389),
        ('City at night in 4K', 'Walks', 2705), ('A short history of maps', 'Old Paper', 966)]
def item(i):
    t, c, d = HITS[i % len(HITS)]
    return {'id': 'demo%07d' % i, 'title': t, 'channel': c, 'duration': d}
for line in sys.stdin:
    r = json.loads(line)
    a = {'n': r['n_'], 'ok': True}
    if r['op'] == 'resolve':
        a.update(item(int(r['id'][4:])))
        a['duration'] = 60 if os.environ.get('KK_SHORT') else a['duration']
        s = dict(headers={}, size=0, vcodec='avc1', acodec='mp4a')
        a.update(video=dict(s, url=WEB + '/v.mp4', w=1280, h=720, fps=30), audio=dict(s, url=WEB + '/a.m4a'))
    elif r['op'] == 'search':
        a['items'] = [item(i) for i in range(len(HITS))]
    print(json.dumps(a), flush=True)
