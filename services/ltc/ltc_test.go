package ltc

import (
	"math"
	"math/rand"
	"testing"

	"github.com/bcc-code/bcc-media-flows/utils/testutils"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	rate      = 48000
	frameSize = rate / FPS
	// 13:50:38:05
	someTime = ((13*60+50)*60+38)*rate + 5*frameSize
	day      = 24 * 60 * 60 * rate
)

func assertStart(t *testing.T, want float64, samples []int16) Result {
	t.Helper()
	got, err := Measure(samples, rate)
	require.NoError(t, err)
	assert.InDelta(t, 0, WrapDay(got.Start-want, day), 2, "start in samples")
	return got
}

func TestMeasure(t *testing.T) {
	for name, start := range map[string]float64{
		"frame boundary":  someTime,
		"middle of frame": someTime + 777,
		"midnight inside": day - 2*rate,
		"midnight":        0,
	} {
		t.Run(name, func(t *testing.T) {
			got := assertStart(t, start, testutils.GenerateLTC(start, 5, 10000, 1))
			assert.GreaterOrEqual(t, got.Frames, 5*FPS-2)
		})
	}
}

func TestMeasure_Signal(t *testing.T) {
	t.Run("inverted", func(t *testing.T) {
		assertStart(t, someTime, testutils.GenerateLTC(someTime, 5, -10000, 1))
	})

	t.Run("quiet", func(t *testing.T) {
		assertStart(t, someTime, testutils.GenerateLTC(someTime, 5, 100, 1))
	})

	t.Run("noisy, with an offset and soft edges", func(t *testing.T) {
		samples := testutils.GenerateLTC(someTime, 5, 10000, 1)
		random := rand.New(rand.NewSource(1))
		smooth := 0.0
		for i, s := range samples {
			smooth += (float64(s) - smooth) * 0.6
			samples[i] = int16(smooth + 1500 + random.NormFloat64()*800)
		}
		assertStart(t, someTime, samples)
	})

	t.Run("begins late", func(t *testing.T) {
		samples := append(make([]int16, 3*rate), testutils.GenerateLTC(someTime+3*rate, 5, 10000, 1)...)
		assertStart(t, someTime, samples)
	})

	t.Run("damaged in places", func(t *testing.T) {
		samples := testutils.GenerateLTC(someTime, 10, 10000, 1)
		for _, second := range []int{2, 5, 7} {
			clear(samples[second*rate : second*rate+500])
		}
		got := assertStart(t, someTime, samples)
		assert.Less(t, got.Frames, 10*FPS-3)
	})
}

func TestMeasure_NoLTC(t *testing.T) {
	random := rand.New(rand.NewSource(1))
	signals := map[string]func(i int) float64{
		"silence":  func(int) float64 { return 0 },
		"tone":     func(i int) float64 { return 10000 * math.Sin(2*math.Pi*1000*float64(i)/rate) },
		"bit tone": func(i int) float64 { return 10000 * math.Sin(2*math.Pi*2000*float64(i)/rate) },
		"noise":    func(int) float64 { return random.NormFloat64() * 5000 },
	}
	for name, signal := range signals {
		t.Run(name, func(t *testing.T) {
			samples := make([]int16, 10*rate)
			for i := range samples {
				samples[i] = int16(signal(i))
			}
			_, err := Measure(samples, rate)
			assert.ErrorIs(t, err, ErrNoLTC)
		})
	}

	_, err := Measure(nil, rate)
	assert.ErrorIs(t, err, ErrNoLTC)

	// 30 fps timecode is the same signal, 20% faster.
	_, err = Measure(testutils.GenerateLTC(someTime, 5, 10000, 1.2), rate)
	assert.ErrorIs(t, err, ErrNoLTC)
}

func TestFormatTimecode(t *testing.T) {
	assert.Equal(t, "13:50:38:05", FormatTimecode(someTime, rate))
	assert.Equal(t, "13:50:38:05", FormatTimecode(someTime-1, rate))
	assert.Equal(t, "23:59:59:24", FormatTimecode(-frameSize, rate))
	assert.Equal(t, "00:00:00:00", FormatTimecode(day, rate))
}
