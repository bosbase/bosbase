#!/bin/bash
# Makes the media of the AI call simulation, runs it against a server and checks the recordings.
#
#   ./simulate.sh http://127.0.0.1:8099                      synthetic media: a tone and a colour per AI
#   ./simulate.sh http://127.0.0.1:8099 a.mp4 b.mp4 c.mp4 d.mp4   real media: a clip of each video per AI
#   CLIP_START=60 CLIP_SECONDS=8 KEEP=1 ./simulate.sh ...      clip offset / length, keep the recordings
#
# Every AI gets a voice (Opus) and a face (VP8). The AIs play them in the calls and record what they receive from each
# other; analyze.py decodes the recordings and checks that the right voice and picture arrived.
set -e
BASE=${1:-http://127.0.0.1:8099}; shift || true
D=$(mktemp -d)
HERE=$(cd "$(dirname "$0")" && pwd)
NAMES=(alice bob carol dave)
OPUS=(-ar 48000 -ac 2 -c:a libopus -b:a 48k -frame_duration 20 -page_duration 20000)
VP8=(-c:v libvpx -b:v 450k -g 24 -f ivf)
if [ $# -ge 4 ]; then
  MODE=real
  for i in 0 1 2 3; do
    n=${NAMES[$i]}; src=${@:$((i+1)):1}
    # a clip of the video: its sound is the voice of the AI, its picture the face (kept vertical, small, 24 fps)
    ffmpeg -loglevel error -y -ss "${CLIP_START:-60}" -t "${CLIP_SECONDS:-8}" -i "$src" -vn "${OPUS[@]}" "$D/$n.ogg"
    ffmpeg -loglevel error -y -ss "${CLIP_START:-60}" -t "${CLIP_SECONDS:-8}" -i "$src" -an -vf "scale=-2:360,fps=24" "${VP8[@]}" "$D/$n.ivf"
  done
else
  MODE=synthetic
  i=0
  for spec in 440:0xff0000 660:0x00ff00 880:0x0000ff 1100:0xffff00; do
    IFS=: read -r f c <<< "$spec"; n=${NAMES[$i]}; i=$((i+1))
    ffmpeg -loglevel error -y -f lavfi -i "sine=frequency=$f:duration=2" "${OPUS[@]}" "$D/$n.ogg"
    ffmpeg -loglevel error -y -f lavfi -i "color=c=$c:s=320x240:r=30:d=2" -c:v libvpx -b:v 400k -g 10 -f ivf "$D/$n.ivf"
  done
fi
(cd "$HERE" && go run . -base "$BASE" ${PASSWORD:+-password "$PASSWORD"} ${RELAY:+-relay} -sim "$D") || echo "(some live checks failed)"
python3 "$HERE/analyze.py" "$D/rec" "$MODE" "$D"
if [ -n "$KEEP" ]; then echo "recordings kept in $D"; else rm -rf "$D"; fi
