package demod_test

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mik3y/readais/internal/demod"
	"github.com/mik3y/readais/internal/source"
)

const recordingsDir = "../../testdata/recordings"

// wantFrames is the number of valid messages currently decoded from each
// sample recording. The recordings are real off-air captures of unknown
// content, so these are regression baselines rather than ground truth: a
// drop means the decoder got worse, a rise means it got better (update the
// number).
var wantFrames = map[string]int{
	// Two receivers that mostly hear the same transmissions, so many of
	// these are one message counted on each side.
	"helsinki.xx.s16le-48k.raw":              395,
	"la-lb.x.wav":                            115,
	"long-beach.x.wav":                       114,
	"rtlfm-2015-04-19-p45.a.s16le-48k.raw":   22,
	"rtlfm-2015-04-19-p45.b.s16le-48k.raw":   30,
	"rtlfm-2015-04-19-p50.a.s16le-48k.raw":   22,
	"rtlfm-2015-04-19-p50.b.s16le-48k.raw":   46,
	"rtlfm-2018-07-15-take1.a.s16le-48k.raw": 5,
	// Nothing decodes from this one yet; it is kept as a target.
	"rtlfm-2018-07-15-take2.a.s16le-48k.raw": 0,
}

// TestRecordings decodes the real-world sample recordings fetched by
// `make recordings`. File names follow <name>.<channels>.<encoding>; see
// the Makefile.
func TestRecordings(t *testing.T) {
	files, _ := filepath.Glob(filepath.Join(recordingsDir, "*.*.*"))
	if len(files) == 0 {
		t.Skip("no sample recordings; run `make recordings` to fetch them")
	}
	for _, path := range files {
		name := filepath.Base(path)
		t.Run(name, func(t *testing.T) {
			got := decodeRecording(t, path)
			want, ok := wantFrames[name]
			if !ok {
				t.Fatalf("decoded %d frames; no baseline for this recording", got)
			}
			if got < want {
				t.Errorf("decoded %d frames, baseline is %d", got, want)
			} else if got > want {
				t.Logf("decoded %d frames, better than the baseline of %d: update it", got, want)
			}
		})
	}
}

func decodeRecording(t *testing.T, path string) int {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	parts := strings.SplitN(filepath.Base(path), ".", 3)
	layout, encoding := parts[1], parts[2]

	var audio *source.AudioReader
	switch encoding {
	case "wav":
		audio, err = source.NewWAVReader(f)
	case "s16le-48k.raw":
		format := source.RawAudio
		format.Channels = len(layout)
		audio, err = source.NewRawAudioReader(f, format)
	default:
		t.Fatalf("unknown encoding %q", encoding)
	}
	if err != nil {
		t.Fatal(err)
	}
	if audio.Format.Rate != demod.AudioRate || audio.Format.Channels != len(layout) {
		t.Fatalf("format %+v does not match the file name", audio.Format)
	}

	frames := 0
	decoders := make([]*demod.Channel, audio.Format.Channels)
	for i := range decoders {
		decoders[i] = demod.NewChannel()
		decoders[i].OnFrame = func([]byte, demod.Span) { frames++ }
	}
	var block [][]float32
	for {
		block, err = audio.Read(4096, block)
		if err == io.EOF {
			return frames
		}
		if err != nil {
			t.Fatal(err)
		}
		for i, samples := range block {
			decoders[i].Process(samples)
		}
	}
}
