package voiceid

import (
	"bytes"
	"encoding/binary"
	"errors"
	"math"
)

// Model is a stretch of speech (one turn, a cluster of turns, or a
// speaker's whole history) in the forms the scores need: the Gaussian for
// BIC, the Baum–Welch stats and adapted means for the likelihood ratio,
// and a sample of the frames to score the other way round.
type Model struct {
	G  Gauss
	St Stats
	Mu [][]float64
	Fr [][]float32
}

// MaxModelFrames caps the frames a model keeps for scoring (6 s of speech).
const MaxModelFrames = 600

// NewModel builds a model from frames against the UBM u.
func (u *GMM) NewModel(frames [][]float32) *Model {
	m := &Model{G: GaussOf(frames), St: u.Stats(frames), Fr: sample(frames, MaxModelFrames)}
	m.Mu = u.Adapt(m.St)
	return m
}

// Pool merges models: statistics add, frames are resampled.
func (u *GMM) Pool(ms []*Model) *Model {
	out := &Model{St: NewStats(u.K(), len(u.Mu[0]))}
	var fr [][]float32
	for _, m := range ms {
		out.G = out.G.Plus(m.G)
		out.St.Add(m.St)
		fr = append(fr, m.Fr...)
	}
	out.Fr = sample(fr, MaxModelFrames)
	out.Mu = u.Adapt(out.St)
	return out
}

func sample(fr [][]float32, n int) [][]float32 {
	if len(fr) <= n {
		return fr
	}
	out := make([][]float32, 0, n)
	step := float64(len(fr)) / float64(n)
	for i := 0; i < n; i++ {
		out = append(out, fr[int(float64(i)*step)])
	}
	return out
}

// Pair is the comparison of two models, piece by piece.
type Pair struct {
	LLR     float64 `json:"llr"`      // symmetric GMM-UBM log-likelihood ratio per frame
	SNorm   float64 `json:"snorm"`    // the same after s-norm
	BIC     float64 `json:"bic"`      // −ΔBIC per frame: > 0 favours one speaker
	Fused   float64 `json:"fused"`    // SNorm + BICWeight·BIC
	LogOdds float64 `json:"log_odds"` // calibrated: log P(same)/P(different)
}

// BICWeight puts −ΔBIC/N (which runs about ±0.2) on the s-norm scale:
// 0.5 per 0.1, the weight that separated best on the station's clips.
const BICWeight = 5.0

// Scorer compares models against a UBM with a cohort for s-norm.
type Scorer struct {
	U      *GMM
	Cohort []*Model
	Cal    Calib
}

// Prepared is a model with its cohort scores worked out once: MC are the
// cohort's frames scored on this model, TC this model's frames scored on
// each cohort member. Comparing two prepared models then costs two
// likelihood ratios and a BIC.
type Prepared struct {
	*Model
	MC, TC []float64
}

// Prepare scores m against the cohort, leaving out members skip(i) says
// are the same speaker or the same conversation.
func (sc *Scorer) Prepare(m *Model, skip func(i int) bool) *Prepared {
	p := &Prepared{Model: m}
	for i, c := range sc.Cohort {
		if skip != nil && skip(i) {
			continue
		}
		p.MC = append(p.MC, sc.U.LLR(c.Fr, m.Mu))
		p.TC = append(p.TC, sc.U.LLR(m.Fr, c.Mu))
	}
	return p
}

// Compare scores two prepared models. The s-norm averages all four
// views (each side as the model, each side as the test), so the result
// doesn't depend on the order.
func (sc *Scorer) Compare(a, b *Prepared) Pair {
	u := sc.U
	var p Pair
	p.LLR = 0.5 * (u.LLR(b.Fr, a.Mu) + u.LLR(a.Fr, b.Mu))
	p.SNorm = 0.5 * (SNorm(p.LLR, a.MC, b.TC) + SNorm(p.LLR, b.MC, a.TC))
	if n := a.G.N + b.G.N; n > 0 {
		p.BIC = -DeltaBIC(a.G, b.G) / n
	}
	p.Fused = p.SNorm + BICWeight*p.BIC
	p.LogOdds = sc.Cal.LogOdds(p.Fused)
	return p
}

// ---------------------------------------------------------------- storage

// Encode stores frames compactly: one scale per dimension (float32) and
// the frames as signed bytes, about 24 bytes per 10 ms of speech. The
// rounding error is under 0.4% of each dimension's range.
func Encode(frames [][]float32) []byte {
	var buf bytes.Buffer
	buf.WriteString("VF1\n")
	binary.Write(&buf, binary.LittleEndian, uint32(len(frames)))
	var sc [Dim]float32
	for _, v := range frames {
		for d, x := range v {
			sc[d] = float32(math.Max(float64(sc[d]), math.Abs(float64(x))))
		}
	}
	for d := range sc {
		if sc[d] == 0 {
			sc[d] = 1
		}
	}
	binary.Write(&buf, binary.LittleEndian, sc)
	row := make([]byte, Dim)
	for _, v := range frames {
		for d, x := range v {
			row[d] = byte(int8(math.Round(float64(x / sc[d] * 127))))
		}
		buf.Write(row)
	}
	return buf.Bytes()
}

// Decode reads what Encode wrote.
func Decode(b []byte) ([][]float32, error) {
	if len(b) < 8+4*Dim || string(b[:4]) != "VF1\n" {
		return nil, errors.New("voiceid: not a feature file")
	}
	n := int(binary.LittleEndian.Uint32(b[4:]))
	var sc [Dim]float32
	if err := binary.Read(bytes.NewReader(b[8:8+4*Dim]), binary.LittleEndian, &sc); err != nil {
		return nil, err
	}
	body := b[8+4*Dim:]
	if len(body) < n*Dim {
		return nil, errors.New("voiceid: short feature file")
	}
	out := make([][]float32, n)
	for t := range out {
		v := make([]float32, Dim)
		for d := range v {
			v[d] = float32(int8(body[t*Dim+d])) / 127 * sc[d]
		}
		out[t] = v
	}
	return out, nil
}
