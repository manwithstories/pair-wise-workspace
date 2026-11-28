package rendition

import (
	"bytes"
	"image/color"
	"testing"

	"github.com/disintegration/imaging"

	"archivist/internal/demux"
	"archivist/internal/model"
)

func pngMaster(seq int64, w, h int) *demux.Record {
	img := imaging.New(w, h, color.NRGBA{R: uint8(seq), G: 40, B: 90, A: 255})
	var buf bytes.Buffer
	if err := imaging.Encode(&buf, img, imaging.PNG); err != nil {
		panic(err)
	}
	return &demux.Record{
		Kind: demux.KindFrame, TrackID: "v0", Rendition: "master",
		Seq: seq, Window: seq / 4, PTS: model.MustRat(90000+seq*3003, 1),
		Duration: model.MustRat(3003, 1),
		Payload:  buf.Bytes(), Size: int64(buf.Len()),
	}
}

func TestFanoutProducesProxiesAndKeepsMaster(t *testing.T) {
	m := pngMaster(0, 320, 180)
	original := append([]byte(nil), m.Payload...)
	f := Fanout{TrackID: "v0", Proxies: []ProxySpec{{Name: "proxy160", Width: 160}}}
	res, err := f.Run([]*demux.Record{m})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Proxies) != 1 || len(res.Failures) != 0 {
		t.Fatalf("proxies=%d failures=%+v", len(res.Proxies), res.Failures)
	}
	proxy := res.Proxies[0]
	if proxy.Rendition != "proxy160" || proxy.Seq != 0 || proxy.PTS.Cmp(m.PTS) != 0 {
		t.Fatalf("proxy metadata wrong: %+v", proxy)
	}
	decoded, err := imaging.Decode(bytes.NewReader(proxy.Payload))
	if err != nil {
		t.Fatal(err)
	}
	if decoded.Bounds().Dx() != 160 {
		t.Fatalf("proxy width = %d", decoded.Bounds().Dx())
	}
	if !bytes.Equal(m.Payload, original) {
		t.Fatal("master payload mutated by fanout")
	}
}

func TestFanoutIsolatesBadFrame(t *testing.T) {
	good := pngMaster(0, 320, 180)
	bad := pngMaster(1, 320, 180)
	bad.Payload = []byte("not-an-image")
	goodOrig := append([]byte(nil), good.Payload...)
	badOrig := append([]byte(nil), bad.Payload...)
	f := Fanout{TrackID: "v0", Proxies: []ProxySpec{
		{Name: "proxy160", Width: 160},
		{Name: "proxy80", Width: 80},
	}}
	res, err := f.Run([]*demux.Record{good, bad})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Proxies) != 2 {
		t.Fatalf("good frame should yield one proxy per spec, got %d", len(res.Proxies))
	}
	if len(res.Failures) != 2 {
		t.Fatalf("bad frame should fail each proxy separately, got %+v", res.Failures)
	}
	if !bytes.Equal(good.Payload, goodOrig) || !bytes.Equal(bad.Payload, badOrig) {
		t.Fatal("master payloads must stay byte-identical after proxy failure")
	}
}
