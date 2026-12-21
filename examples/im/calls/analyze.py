#!/usr/bin/env python3
"""Decodes the recordings of the AI call simulation and checks their content.

    analyze.py <rec dir> synthetic|real <media dir>

Every recording is <receiver>_from_<sender>.ogg|ivf.
  synthetic: the audio of a sender contains its own frequency (alice 440 Hz, bob 660, carol 880, dave 1100) and its video its
             own colour (red, green, blue, yellow).
  real:      the recording is compared with the media the sender played (<media dir>/<sender>.ogg|ivf): the audio by its
             waveform correlation, the video frame by frame (every received frame must be the frame of the sender's clip,
             and not look more like the clip of any other AI)."""
import os, subprocess, sys
import numpy as np

REC, MODE, MEDIA = sys.argv[1], sys.argv[2], sys.argv[3]
NAMES = ["alice", "bob", "carol", "dave"]
FREQ = dict(zip(NAMES, [440, 660, 880, 1100]))
COLOR = dict(zip(NAMES, [(255, 0, 0), (0, 255, 0), (0, 0, 255), (255, 255, 0)]))
ok = bad = 0

def check(cond, what):
    global ok, bad
    ok, bad = ok + bool(cond), bad + (not cond)
    print(("PASS  " if cond else "FAIL  ") + what)

def pcm(path, rate=16000):
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", path, "-f", "s16le", "-ac", "1", "-ar", str(rate), "-"], capture_output=True).stdout
    return np.frombuffer(raw, dtype=np.int16).astype(float)

def thumbs(path, w=18, h=32):
    """Every frame as a small gray picture (a vector)."""
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", path, "-vf", f"scale={w}:{h}", "-f", "rawvideo", "-pix_fmt", "gray", "-"], capture_output=True).stdout
    n = len(raw) // (w * h)
    return np.frombuffer(raw[: n * w * h], dtype=np.uint8).reshape(n, w * h).astype(float)

def colors(path):
    raw = subprocess.run(["ffmpeg", "-v", "error", "-i", path, "-vf", "scale=8:8", "-f", "rawvideo", "-pix_fmt", "rgb24", "-"], capture_output=True).stdout
    n = len(raw) // 192
    return np.frombuffer(raw[: n * 192], dtype=np.uint8).reshape(n, -1, 3).mean(axis=1) if n else np.zeros((0, 3))

def dominant(x):
    x = x[len(x) // 10:]
    spec = np.abs(np.fft.rfft(x * np.hanning(len(x))))
    return np.fft.rfftfreq(len(x), 1 / 16000)[spec.argmax()]

def corr_with(rec, src):
    """Best normalised cross correlation of the recording with a looping source (the AIs replay their clip)."""
    if len(rec) < 16000 or len(src) < 16000:
        return 0.0
    loop = np.tile(src, int(np.ceil((len(rec) + len(src)) / len(src))) + 1)
    n = 1 << int(np.ceil(np.log2(len(loop) + len(rec))))
    cc = np.fft.irfft(np.fft.rfft(loop, n) * np.conj(np.fft.rfft(rec, n)), n)[: len(loop) - len(rec)]
    # normalise by the energy of every window of the loop
    c2 = np.concatenate([[0], np.cumsum(loop ** 2)])
    win = c2[len(rec):len(rec) + len(cc)] - c2[: len(cc)]
    return float(np.max(cc / (np.sqrt(win) * np.linalg.norm(rec) + 1e-9)))

src_pcm, src_th = {}, {}
if MODE == "real":
    for n in NAMES:
        src_pcm[n] = pcm(os.path.join(MEDIA, n + ".ogg"))
        src_th[n] = thumbs(os.path.join(MEDIA, n + ".ivf"))

def nearest(frames, bank):
    """Distance of every frame to its nearest frame of the bank (root mean square gray difference)."""
    d = np.sqrt(((frames[:, None, :] - bank[None, :, :]) ** 2).mean(axis=2))
    return d.min(axis=1)

for scen in sorted(os.listdir(REC)):
    d = os.path.join(REC, scen)
    for f in sorted(os.listdir(d)):
        recv, rest = f.split("_from_")
        sender, ext = rest.rsplit(".", 1)
        p = os.path.join(d, f)
        if ext == "ogg":
            x = pcm(p); secs = len(x) / 16000
            if MODE == "synthetic":
                freq = dominant(x) if secs > 0.5 else 0
                check(secs >= 2.0 and abs(freq - FREQ[sender]) < 25, f"{scen}: {recv} hears {sender} ({secs:.1f}s, {freq:.0f} Hz, expected {FREQ[sender]} Hz)")
            else:
                c = {n: corr_with(x, src_pcm[n]) for n in NAMES}
                other = max(v for n, v in c.items() if n != sender)
                check(secs >= 3 and c[sender] > 0.9 and c[sender] > other + 0.3, f"{scen}: {recv} hears {sender}'s voice ({secs:.1f}s, waveform correlation {c[sender]:.3f}, best other voice {other:.2f})")
        else:
            if MODE == "synthetic":
                fr = colors(p); mean = fr.mean(axis=0) if len(fr) else np.zeros(3)
                good = len(fr) and all(abs(mean[i] - COLOR[sender][i]) < 60 for i in range(3))
                check(len(fr) >= 20 and good, f"{scen}: {recv} sees {sender} ({len(fr)} frames, colour {tuple(int(v) for v in mean)}, expected {COLOR[sender]})")
            else:
                fr = thumbs(p)
                if len(fr) < 20:
                    check(False, f"{scen}: {recv} sees {sender} (only {len(fr)} frames)"); continue
                own = nearest(fr, src_th[sender])
                others = np.minimum.reduce([nearest(fr, src_th[n]) for n in NAMES if n != sender])
                share = float((own < others).mean())
                check(share > 0.95 and np.median(own) < 6, f"{scen}: {recv} sees {sender}'s picture ({len(fr)} frames, {share*100:.0f}% match their clip best, median error {np.median(own):.1f}/255)")
print(f"\nrecordings analysed: {ok} passed, {bad} failed")
sys.exit(1 if bad else 0)
