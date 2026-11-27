package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types/events"
	"go.mau.fi/whatsmeow/util/cbcutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
)

func TestParseOpsiStikerAudio(t *testing.T) {
	cases := []struct {
		arg        string
		subcmd     string
		utuh       bool
		audioAsli  bool
		customMeta bool
		pack       string
		author     string
	}{
		{arg: "", subcmd: "", utuh: false, audioAsli: false},
		{arg: "utuh", subcmd: "", utuh: true},
		{arg: "full asli", subcmd: "", utuh: true, audioAsli: true},
		{arg: "original crop", subcmd: "", utuh: false, audioAsli: true},
		{arg: "utuh Meme Pack | Rizal", subcmd: "", utuh: true, customMeta: true, pack: "Meme Pack", author: "Rizal"},
		{arg: "| Penulis", subcmd: "", customMeta: true, pack: stikerPackDefault, author: "Penulis"},
		{arg: "audio", subcmd: "audio"},
		{arg: "suara", subcmd: "audio"},
		{arg: "audio reset", subcmd: "reset"},
		{arg: "audio hapus", subcmd: "reset"},
		{arg: "reset", subcmd: "reset"},
		{arg: "help", subcmd: "help"},
	}

	for _, tc := range cases {
		got := parseOpsiStikerAudio(tc.arg)
		if got.Subcmd != tc.subcmd || got.Utuh != tc.utuh || got.AudioAsli != tc.audioAsli || got.CustomMeta != tc.customMeta {
			t.Errorf("parseOpsiStikerAudio(%q) = %+v, want subcmd=%q utuh=%v audioAsli=%v customMeta=%v",
				tc.arg, got, tc.subcmd, tc.utuh, tc.audioAsli, tc.customMeta)
		}
		if tc.customMeta && (got.Pack != tc.pack || got.Author != tc.author) {
			t.Errorf("parseOpsiStikerAudio(%q) meta = (%q, %q), want (%q, %q)",
				tc.arg, got.Pack, got.Author, tc.pack, tc.author)
		}
	}
}

func TestTeksPerintah(t *testing.T) {
	if got := teksPerintah(&waE2E.Message{Conversation: proto.String("/sa")}); got != "/sa" {
		t.Errorf("Conversation = %q", got)
	}
	if got := teksPerintah(&waE2E.Message{ExtendedTextMessage: &waE2E.ExtendedTextMessage{Text: proto.String("!sa utuh")}}); got != "!sa utuh" {
		t.Errorf("ExtendedText = %q", got)
	}

	imgMsg := &waE2E.Message{ImageMessage: &waE2E.ImageMessage{Caption: proto.String("/sa")}}
	if got := teksPerintah(imgMsg); got != "/sa" {
		t.Errorf("Image Caption = %q", got)
	}
	if got := teksPesan(imgMsg); got != "" {
		t.Errorf("teksPesan untuk ImageMessage harus tetap kosong, dapat %q", got)
	}

	vidMsg := &waE2E.Message{VideoMessage: &waE2E.VideoMessage{Caption: proto.String("/sa asli")}}
	if got := teksPerintah(vidMsg); got != "/sa asli" {
		t.Errorf("Video Caption = %q", got)
	}

	docMsg := &waE2E.Message{DocumentMessage: &waE2E.DocumentMessage{Caption: proto.String("/sa full")}}
	if got := teksPerintah(docMsg); got != "/sa full" {
		t.Errorf("Document Caption = %q", got)
	}
}

func TestBangunPesanStikerAudioDanWireFormat(t *testing.T) {
	upSticker := whatsmeow.UploadResponse{
		URL:           "https://mmg.whatsapp.net/d/f/sticker.enc",
		DirectPath:    "/d/f/sticker.enc",
		MediaKey:      []byte("0123456789abcdef0123456789abcdef"),
		FileEncSHA256: []byte("enc-sticker-sha"),
		FileSHA256:    []byte("plain-sticker-sha"),
		FileLength:    12345,
	}
	upAudio := whatsmeow.UploadResponse{
		URL:           "https://mmg.whatsapp.net/d/f/audio.enc",
		DirectPath:    "/d/f/audio.enc",
		MediaKey:      []byte("fedcba9876543210fedcba9876543210"),
		FileEncSHA256: []byte("enc-audio-sha"),
		FileSHA256:    []byte("plain-audio-sha"),
		FileLength:    4567,
	}
	sidecar := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10}
	nowTime := time.Unix(1795700000, 0)

	msg := bangunPesanStikerAudio(upSticker, upAudio, sidecar, true, 4, nowTime)

	// 1. Verifikasi events.UnwrapMessage dan bukaPembungkus membuka AudioStickerMessage.
	unwrapped := events.UnwrapMessage(msg)
	if unwrapped.GetStickerMessage() == nil || unwrapped.GetStickerMessage().GetAudioMessage() == nil {
		t.Fatalf("events.UnwrapMessage gagal membuka AudioStickerMessage: %+v", unwrapped)
	}
	if got := unwrapped.GetStickerMessage().GetAudioMessage().GetSeconds(); got != 4 {
		t.Errorf("AudioMessage.Seconds = %d, mau 4", got)
	}
	if !unwrapped.GetStickerMessage().GetIsAnimated() {
		t.Error("IsAnimated harus true")
	}

	buka, isVO := bukaPembungkus(msg, false)
	if isVO || buka.GetStickerMessage() == nil || buka.GetStickerMessage().GetAudioMessage() == nil {
		t.Fatalf("bukaPembungkus gagal membuka AudioStickerMessage: isVO=%v buka=%+v", isVO, buka)
	}

	// 2. Verifikasi struktur wire protobuf persis:
	// Message(134: FutureProofMessage) -> (1: Message) -> (26: StickerMessage) -> (26: AudioMessage)
	wire, err := proto.Marshal(msg)
	if err != nil {
		t.Fatalf("proto.Marshal gagal: %v", err)
	}
	fpBytes, ok := cariFieldBytesWire(wire, 134)
	if !ok {
		t.Fatal("tag 134 (audioStickerMessage) tidak ditemukan di wire protobuf")
	}
	innerMsgBytes, ok := cariFieldBytesWire(fpBytes, 1)
	if !ok {
		t.Fatal("tag 1 (FutureProofMessage.message) tidak ditemukan")
	}
	stickerBytes, ok := cariFieldBytesWire(innerMsgBytes, 26)
	if !ok {
		t.Fatal("tag 26 (Message.stickerMessage) tidak ditemukan")
	}
	audioBytes, ok := cariFieldBytesWire(stickerBytes, 26)
	if !ok {
		t.Fatal("tag 26 (StickerMessage.audioMessage) tidak ditemukan")
	}
	var decodedAudio waE2E.AudioMessage
	if err := proto.Unmarshal(audioBytes, &decodedAudio); err != nil {
		t.Fatalf("gagal unmarshal AudioMessage dari tag 26: %v", err)
	}
	if decodedAudio.GetMimetype() != "audio/ogg; codecs=opus" || len(decodedAudio.GetStreamingSidecar()) != 10 {
		t.Errorf("isi AudioMessage hasil decode wire tidak sesuai: %+v", &decodedAudio)
	}
}

func cariFieldBytesWire(b []byte, target protowire.Number) ([]byte, bool) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return nil, false
		}
		b = b[n:]
		if typ == protowire.BytesType {
			val, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return nil, false
			}
			if num == target {
				return val, true
			}
			b = b[m:]
		} else {
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return nil, false
			}
			b = b[m:]
		}
	}
	return nil, false
}

func TestBuatStreamingSidecarAudio(t *testing.T) {
	mediaKey := make([]byte, 32)
	for i := range mediaKey {
		mediaKey[i] = byte(i + 1)
	}

	hitungEncHash := func(plain []byte) []byte {
		exp := hkdfutil.SHA256(mediaKey, nil, []byte(whatsmeow.MediaAudio), 112)
		iv, cipherKey, macKey := exp[:16], exp[16:48], exp[48:80]
		ct, err := cbcutil.Encrypt(cipherKey, iv, plain)
		if err != nil {
			t.Fatalf("Encrypt gagal: %v", err)
		}
		h := hmac.New(sha256.New, macKey)
		h.Write(iv)
		h.Write(ct)
		uploaded := append(ct, h.Sum(nil)[:10]...)
		sum := sha256.Sum256(uploaded)
		return sum[:]
	}

	// Kasus 1: < 64 KiB -> 1 blok sidecar (10 byte)
	small := make([]byte, 1024)
	sidecarSmall, err := buatStreamingSidecarAudio(small, mediaKey, hitungEncHash(small))
	if err != nil {
		t.Fatalf("sidecar small gagal: %v", err)
	}
	if len(sidecarSmall) != 10 {
		t.Errorf("panjang sidecar small = %d, mau 10", len(sidecarSmall))
	}

	// Kasus 2: > 128 KiB (150 KiB) -> 3 blok sidecar (30 byte)
	large := make([]byte, 150*1024)
	for i := range large {
		large[i] = byte(i)
	}
	sidecarLarge, err := buatStreamingSidecarAudio(large, mediaKey, hitungEncHash(large))
	if err != nil {
		t.Fatalf("sidecar large gagal: %v", err)
	}
	if len(sidecarLarge) != 30 {
		t.Errorf("panjang sidecar large = %d, mau 30", len(sidecarLarge))
	}

	// Kasus 3: hash tidak cocok -> error
	badHash := make([]byte, 32)
	if _, err := buatStreamingSidecarAudio(small, mediaKey, badHash); err == nil {
		t.Error("seharusnya mengembalikan error jika fileEncSHA256 tidak cocok")
	}
}

func TestKonversiFFmpegDanWebPExif(t *testing.T) {
	if _, err := exec.LookPath(pathFFmpeg()); err != nil {
		t.Skip("ffmpeg tidak tersedia di PATH")
	}
	if _, err := exec.LookPath(pathFFprobe()); err != nil {
		t.Skip("ffprobe tidak tersedia di PATH")
	}

	dir := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()

	// Buat video uji 1.5s (320x240) + audio sinus 440Hz, serta gambar uji PNG (400x200).
	vidPath := filepath.Join(dir, "sample.mp4")
	if _, err := execFFmpeg(ctx,
		"-f", "lavfi", "-i", "testsrc=duration=1.5:size=320x240:rate=15",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=1.5",
		"-c:v", "libx264", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", vidPath,
	); err != nil {
		t.Fatalf("gagal membuat video uji: %v", err)
	}
	imgPath := filepath.Join(dir, "sample.png")
	if _, err := execFFmpeg(ctx,
		"-f", "lavfi", "-i", "color=c=blue:s=400x200", "-frames:v", "1", imgPath,
	); err != nil {
		t.Fatalf("gagal membuat gambar uji: %v", err)
	}

	vidData, err := os.ReadFile(vidPath)
	if err != nil {
		t.Fatal(err)
	}
	imgData, err := os.ReadFile(imgPath)
	if err != nil {
		t.Fatal(err)
	}

	// 1. Konversi video ke WebP animasi (crop dan utuh)
	for _, utuh := range []bool{false, true} {
		webpVid, anim, dur, err := konversiVideoWebP(ctx, dir, vidData, utuh, "Pack Uji", "Bot Uji")
		if err != nil {
			t.Fatalf("konversiVideoWebP(utuh=%v) gagal: %v", utuh, err)
		}
		if !anim {
			t.Errorf("konversiVideoWebP(utuh=%v) harus animasi", utuh)
		}
		if len(webpVid) > stikerMaksAnimasi || dur <= 0 {
			t.Errorf("hasil video WebP tidak sesuai batas: size=%d dur=%.2f", len(webpVid), dur)
		}
		wp, err := inspeksiWebP(webpVid)
		if err != nil || wp.Width != 512 || wp.Height != 512 || !wp.Animated {
			t.Errorf("inspeksiWebP(utuh=%v) = %+v err=%v", utuh, wp, err)
		}
		meta, err := bacaExifWebP(webpVid)
		if err != nil || meta["sticker-pack-name"] != "Pack Uji" || meta["sticker-pack-publisher"] != "Bot Uji" {
			t.Errorf("EXIF video WebP salah: meta=%v err=%v", meta, err)
		}
	}

	// 2. Konversi audio dari video ke OGG/Opus
	ogg, detik, err := konversiAudioOpus(ctx, dir, vidData, stikerMaksDurasi)
	if err != nil {
		t.Fatalf("konversiAudioOpus gagal: %v", err)
	}
	if len(ogg) == 0 || len(ogg) > stikerMaksAudioByte || detik < 1 {
		t.Errorf("hasil OGG tidak valid: size=%d detik=%d", len(ogg), detik)
	}

	// 3. Konversi gambar ke WebP statis (crop dan utuh)
	for _, utuh := range []bool{false, true} {
		webpImg, err := konversiGambarWebP(ctx, dir, imgData, utuh, "Foto Pack", "Author")
		if err != nil {
			t.Fatalf("konversiGambarWebP(utuh=%v) gagal: %v", utuh, err)
		}
		if len(webpImg) > stikerMaksStatis {
			t.Errorf("stiker statis melebihi 100 KB: %d", len(webpImg))
		}
		wp, err := inspeksiWebP(webpImg)
		if err != nil || wp.Width != 512 || wp.Height != 512 || wp.Animated {
			t.Errorf("inspeksiWebP gambar(utuh=%v) = %+v err=%v", utuh, wp, err)
		}
		meta, err := bacaExifWebP(webpImg)
		if err != nil || meta["sticker-pack-name"] != "Foto Pack" || meta["sticker-pack-publisher"] != "Author" {
			t.Errorf("EXIF gambar WebP salah: meta=%v err=%v", meta, err)
		}
	}
}
