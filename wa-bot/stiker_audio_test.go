package main

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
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

		// 4. Finalisasi stiker audio dari gambar statis harus jadi single-frame animated WebP + sound-sha256
		animStatic, err := siapkanWebPStikerAudio(webpImg, "Foto Pack", "Author", ogg, detik)
		if err != nil {
			t.Fatalf("siapkanWebPStikerAudio(gambar utuh=%v) gagal: %v", utuh, err)
		}
		if len(animStatic) > stikerMaksAnimasi {
			t.Errorf("stiker audio statis melebihi 500 KB: %d", len(animStatic))
		}
		wpAnim, err := inspeksiWebP(animStatic)
		if err != nil || !wpAnim.Animated || wpAnim.Frames < 1 || wpAnim.Width != 512 || wpAnim.Height != 512 {
			t.Errorf("single-frame animated WebP tidak valid (utuh=%v): %+v err=%v", utuh, wpAnim, err)
		}
		metaAnim, err := bacaExifWebP(animStatic)
		wantSoundHash := base64.StdEncoding.EncodeToString(func() []byte { s := sha256.Sum256(ogg); return s[:] }())
		if err != nil || metaAnim["sound-sha256"] != wantSoundHash {
			t.Errorf("sound-sha256 EXIF gambar tidak cocok: got=%v want=%s err=%v", metaAnim["sound-sha256"], wantSoundHash, err)
		}
		verifikasiWebPAnimasiTunggal(t, ctx, dir, animStatic)
	}

	// 5. Finalisasi stiker audio dari video animasi harus menyertakan sound-sha256
	webpVid, _, _, err := konversiVideoWebP(ctx, dir, vidData, false, "Video Pack", "Bot")
	if err != nil {
		t.Fatalf("konversiVideoWebP gagal: %v", err)
	}
	animVid, err := siapkanWebPStikerAudio(webpVid, "Video Pack", "Bot", ogg, detik)
	if err != nil {
		t.Fatalf("siapkanWebPStikerAudio(video) gagal: %v", err)
	}
	metaVid, err := bacaExifWebP(animVid)
	wantSoundHash := hitungSoundSHA256(ogg)
	if err != nil || metaVid["sound-sha256"] != wantSoundHash || metaVid["sticker-pack-name"] != "Video Pack" {
		t.Errorf("EXIF video stiker audio salah: meta=%v wantHash=%s err=%v", metaVid, wantSoundHash, err)
	}
}

func verifikasiWebPAnimasiTunggal(t *testing.T, ctx context.Context, dir string, data []byte) {
	t.Helper()
	if len(data) < 12 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		t.Fatalf("header RIFF/WEBP tidak valid")
	}
	var order []string
	var anmfPayload []byte
	offset := 12
	for offset+8 <= len(data) {
		ctype := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		pad := size % 2
		if body+size+pad > len(data) {
			t.Fatalf("chunk %s melewati batas file", ctype)
		}
		order = append(order, ctype)
		switch ctype {
		case "VP8X":
			if size != 10 {
				t.Fatalf("ukuran VP8X = %d, mau 10", size)
			}
			flags := data[body]
			if flags&0x02 == 0 || flags&0x08 == 0 {
				t.Errorf("flag VP8X harus set animation(0x02) & exif(0x08), got 0x%02x", flags)
			}
			if w := readUint24LE(data[body+4:body+7]) + 1; w != stikerUkuran {
				t.Errorf("lebar VP8X = %d, mau %d", w, stikerUkuran)
			}
			if h := readUint24LE(data[body+7:body+10]) + 1; h != stikerUkuran {
				t.Errorf("tinggi VP8X = %d, mau %d", h, stikerUkuran)
			}
		case "ANIM":
			if size != 6 {
				t.Errorf("ukuran ANIM = %d, mau 6", size)
			}
		case "ANMF":
			if size < 24 {
				t.Fatalf("ukuran ANMF terlalu kecil: %d", size)
			}
			anmfPayload = data[body : body+size]
			if fw := readUint24LE(anmfPayload[6:9]) + 1; fw != stikerUkuran {
				t.Errorf("lebar frame ANMF = %d, mau %d", fw, stikerUkuran)
			}
			if fh := readUint24LE(anmfPayload[9:12]) + 1; fh != stikerUkuran {
				t.Errorf("tinggi frame ANMF = %d, mau %d", fh, stikerUkuran)
			}
			if dur := readUint24LE(anmfPayload[12:15]); dur < 1000 {
				t.Errorf("durasi ANMF = %d ms, mau >= 1000", dur)
			}
		}
		offset = body + size + pad
	}
	if offset != len(data) {
		t.Fatalf("sisa byte setelah chunk WebP: offset=%d len=%d", offset, len(data))
	}
	if len(order) < 4 || order[0] != "VP8X" || order[1] != "ANIM" || order[2] != "ANMF" || order[len(order)-1] != "EXIF" {
		t.Errorf("urutan chunk WebP animasi tunggal tidak sesuai: %v", order)
	}

	// Validasi sub-chunk di dalam ANMF (mulai byte 16) dan pastikan bitstream frame valid saat diekstrak ke still WebP.
	inner := anmfPayload[16:]
	innerOff := 0
	var frameChunks [][]byte
	hasAlpha := false
	hasBitstream := false
	for innerOff+8 <= len(inner) {
		ctype := string(inner[innerOff : innerOff+4])
		size := int(binary.LittleEndian.Uint32(inner[innerOff+4 : innerOff+8]))
		end := innerOff + 8 + size + (size % 2)
		if end > len(inner) {
			t.Fatalf("sub-chunk %s di ANMF melewati batas (%d > %d)", ctype, end, len(inner))
		}
		switch ctype {
		case "ALPH":
			hasAlpha = true
		case "VP8L":
			hasAlpha = true
			hasBitstream = true
		case "VP8 ":
			hasBitstream = true
		}
		frameChunks = append(frameChunks, inner[innerOff:end])
		innerOff = end
	}
	if innerOff != len(inner) {
		t.Fatalf("sub-chunk ANMF tidak berakhir tepat: off=%d len=%d", innerOff, len(inner))
	}
	if !hasBitstream {
		t.Fatal("tidak ditemukan bitstream VP8/VP8L di dalam ANMF")
	}

	var stillChunks [][]byte
	if hasAlpha {
		vp8x := make([]byte, 10)
		vp8x[0] = 0x10
		writeUint24LE(vp8x[4:7], stikerUkuran-1)
		writeUint24LE(vp8x[7:10], stikerUkuran-1)
		stillChunks = append(stillChunks, buatChunkRIFF("VP8X", vp8x))
	}
	stillChunks = append(stillChunks, frameChunks...)
	bodyLen := 4
	for _, c := range stillChunks {
		bodyLen += len(c)
	}
	still := make([]byte, 8+bodyLen)
	copy(still[0:4], "RIFF")
	binary.LittleEndian.PutUint32(still[4:8], uint32(bodyLen))
	copy(still[8:12], "WEBP")
	pos := 12
	for _, c := range stillChunks {
		copy(still[pos:], c)
		pos += len(c)
	}
	extractedPath := filepath.Join(dir, "extracted_frame.webp")
	if err := os.WriteFile(extractedPath, still, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := execFFmpeg(ctx, "-loglevel", "error", "-i", extractedPath, "-f", "null", "-"); err != nil {
		t.Errorf("ffmpeg gagal decode bitstream frame dari ANMF: %v", err)
	}
}

func TestCacheAudioStikerPersistensi(t *testing.T) {
	dir := t.TempDir()
	cachePath := filepath.Join(dir, "sub", "stiker_audio_cache.json")

	t.Cleanup(func() {
		initCacheAudioStiker("")
	})

	initCacheAudioStiker(cachePath)
	sampel := []byte("OggS-fake-opus-payload")
	simpanAudioStikerChat("628123456@s.whatsapp.net", sampel, 4)

	// Reset in-memory map lalu muat ulang dari disk.
	cacheAudioStiker.Lock()
	cacheAudioStiker.perChat = map[string]audioStikerTersimpan{}
	cacheAudioStiker.Unlock()

	initCacheAudioStiker(cachePath)
	got, ok := ambilAudioStikerChat("628123456@s.whatsapp.net")
	if !ok {
		t.Fatal("audio tersimpan tidak termuat kembali dari disk")
	}
	if string(got.Data) != string(sampel) || got.Detik != 4 {
		t.Errorf("data cache tidak cocok: got=(%q, %d), want=(%q, 4)", string(got.Data), got.Detik, string(sampel))
	}

	// Hapus harus ikut menghapus dari file di disk.
	if !hapusAudioStikerChat("628123456@s.whatsapp.net") {
		t.Fatal("hapusAudioStikerChat harus mengembalikan true")
	}
	initCacheAudioStiker(cachePath)
	if _, ok := ambilAudioStikerChat("628123456@s.whatsapp.net"); ok {
		t.Error("audio yang sudah dihapus masih muncul setelah reload disk")
	}

	// Entri yang sudah lewat stikerAudioTTL harus terbuang saat load.
	cacheAudioStiker.Lock()
	cacheAudioStiker.perChat["expired@s.whatsapp.net"] = audioStikerTersimpan{
		Data:         []byte("lama"),
		Detik:        2,
		DisimpanPada: time.Now().Add(-stikerAudioTTL - time.Hour),
	}
	simpanCacheAudioStikerDiskLocked()
	cacheAudioStiker.Unlock()

	initCacheAudioStiker(cachePath)
	if _, ok := ambilAudioStikerChat("expired@s.whatsapp.net"); ok {
		t.Error("entri kadaluarsa seharusnya terbuang saat initCacheAudioStiker")
	}
}

func TestBacaExifBigEndian(t *testing.T) {
	// Bangun WebP minimal valid dengan EXIF bertipe big-endian ("MM").
	vp8 := make([]byte, 10)
	// Keyframe VP8: 3 bytes frame tag + 0x9d 0x01 0x2a + width (512) + height (512)
	vp8[3], vp8[4], vp8[5] = 0x9d, 0x01, 0x2a
	binary.LittleEndian.PutUint16(vp8[6:8], 512)
	binary.LittleEndian.PutUint16(vp8[8:10], 512)

	jsonPayload := []byte(`{"sticker-pack-id":"p1","sound-sha256":"abc123=="}`)
	tiff := []byte{
		0x4d, 0x4d, 0x00, 0x2a, 0x00, 0x00, 0x00, 0x08,
		0x00, 0x01, 0x57, 0x41, 0x00, 0x07, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, 0x00, 0x16,
	}
	binary.BigEndian.PutUint32(tiff[14:18], uint32(len(jsonPayload)))
	exifChunk := buatChunkRIFF("EXIF", append(tiff, jsonPayload...))
	vp8Chunk := buatChunkRIFF("VP8 ", vp8)

	bodyLen := 4 + len(vp8Chunk) + len(exifChunk)
	webp := make([]byte, 8+bodyLen)
	copy(webp[0:4], "RIFF")
	binary.LittleEndian.PutUint32(webp[4:8], uint32(bodyLen))
	copy(webp[8:12], "WEBP")
	copy(webp[12:], vp8Chunk)
	copy(webp[12+len(vp8Chunk):], exifChunk)

	meta, err := bacaExifWebP(webp)
	if err != nil {
		t.Fatalf("bacaExifWebP big-endian gagal: %v", err)
	}
	if meta["sound-sha256"] != "abc123==" {
		t.Errorf("sound-sha256 = %v, want abc123==", meta["sound-sha256"])
	}
}
