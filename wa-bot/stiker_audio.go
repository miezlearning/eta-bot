package main

// stiker_audio.go -- pembuat stiker WhatsApp bersuara (Audio Sticker).
//
// Format native WhatsApp Audio Sticker:
//
//	Message.AudioStickerMessage (tag 134, FutureProofMessage)
//	 └─ Message.StickerMessage (tag 26, WebP 512x512)
//	     └─ StickerMessage_AudioMessage (tag 26, OGG/Opus + StreamingSidecar)
//
// Membutuhkan ffmpeg dan ffprobe di PATH (atau FFMPEG_PATH / FFPROBE_PATH).

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.mau.fi/whatsmeow"
	"go.mau.fi/whatsmeow/proto/waE2E"
	"go.mau.fi/whatsmeow/types"
	"go.mau.fi/whatsmeow/util/cbcutil"
	"go.mau.fi/whatsmeow/util/hkdfutil"
	"google.golang.org/protobuf/proto"
)

const (
	stikerUkuran           = 512
	stikerMaksStatis       = 100_000
	stikerMaksAnimasi      = 500_000
	stikerCadanganExif     = 2_000
	stikerMaksDurasi       = 10.0
	stikerMaksAudioByte    = 256_000
	stikerMaksInputByte    = 16 << 20
	stikerAudioTTL         = 7 * 24 * time.Hour
	stikerPackDefault      = "Audio Sticker"
	stikerPublisherDefault = "Bot e-TA"
)

type audioStikerTersimpan struct {
	Data         []byte
	Detik        uint32
	DisimpanPada time.Time
}

var (
	semStikerAudio       = make(chan struct{}, 2)
	pathCacheAudioStiker string
	cacheAudioStiker     = struct {
		sync.Mutex
		perChat map[string]audioStikerTersimpan
	}{perChat: map[string]audioStikerTersimpan{}}
)

type opsiStikerAudio struct {
	Subcmd     string // "", "audio", "reset", "help"
	Utuh       bool
	AudioAsli  bool
	Pack       string
	Author     string
	CustomMeta bool
}

func (o opsiStikerAudio) meta() (string, string) {
	if o.CustomMeta {
		return o.Pack, o.Author
	}
	return stikerPackDefault, stikerPublisherDefault
}

func parseOpsiStikerAudio(arg string) opsiStikerAudio {
	var opsi opsiStikerAudio
	fields := strings.Fields(strings.TrimSpace(arg))
	if len(fields) == 0 {
		return opsi
	}

	first := strings.ToLower(fields[0])
	switch first {
	case "audio", "suara", "setaudio":
		if len(fields) > 1 {
			second := strings.ToLower(fields[1])
			if second == "hapus" || second == "reset" || second == "default" || second == "padrao" {
				opsi.Subcmd = "reset"
				return opsi
			}
		}
		opsi.Subcmd = "audio"
		return opsi
	case "reset", "hapus":
		opsi.Subcmd = "reset"
		return opsi
	case "help", "bantuan":
		opsi.Subcmd = "help"
		return opsi
	}

	var sisa []string
	for _, tok := range fields {
		switch strings.ToLower(tok) {
		case "full", "utuh", "penuh", "fit", "inteiro":
			opsi.Utuh = true
		case "crop", "potong":
			opsi.Utuh = false
		case "asli", "original":
			opsi.AudioAsli = true
		default:
			sisa = append(sisa, tok)
		}
	}

	rest := strings.TrimSpace(strings.Join(sisa, " "))
	if strings.Contains(rest, "|") {
		left, right, _ := strings.Cut(rest, "|")
		opsi.Pack = strings.TrimSpace(left)
		opsi.Author = strings.TrimSpace(right)
		if opsi.Pack == "" {
			opsi.Pack = stikerPackDefault
		}
		opsi.CustomMeta = true
	}
	return opsi
}

func teksBantuanStikerAudio() string {
	return strings.Join([]string{
		"*Cara Membuat Stiker Audio (/sa)*",
		"",
		"1. *Dari video bersuara:* kirim atau reply video dengan `/sa`",
		"2. *Gabung langsung (1 langkah):* reply voice note / audio / video / stiker audio sambil kirim foto/video dengan caption `/sa`",
		"3. *Simpan audio dulu:* reply voice note / audio / video / stiker audio dengan `/sa audio`, lalu kirim atau reply foto/video/stiker dengan `/sa`",
		"",
		"Opsi tambahan:",
		"- `utuh` / `full`: tampilkan gambar utuh tanpa terpotong (contoh: `/sa utuh`)",
		"- `asli`: pakai suara asli video meski ada audio tersimpan (`/sa asli`)",
		"- `Pack|Author`: atur nama pack stiker (`/sa Meme|Rizal`)",
		"- `/sa audio`: simpan audio di chat ini hingga 7 hari",
		"- `/sa reset`: hapus audio tersimpan di chat ini",
		"",
		"Catatan: pemutaran suara stiker didukung di aplikasi WhatsApp HP (Android/iOS), WhatsApp Web biasanya hanya menampilkan stikernya.",
	}, "\n")
}

func initCacheAudioStiker(path string) {
	cacheAudioStiker.Lock()
	defer cacheAudioStiker.Unlock()

	pathCacheAudioStiker = path
	cacheAudioStiker.perChat = map[string]audioStikerTersimpan{}
	if path == "" {
		return
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) && logger != nil {
			logger.Warnf("gagal membaca cache audio stiker %s: %v", path, err)
		}
		return
	}
	var loaded map[string]audioStikerTersimpan
	if err := json.Unmarshal(raw, &loaded); err != nil {
		if logger != nil {
			logger.Warnf("gagal decode cache audio stiker %s: %v", path, err)
		}
		return
	}
	nowTime := time.Now()
	for k, ent := range loaded {
		if k == "" || len(ent.Data) == 0 || nowTime.Sub(ent.DisimpanPada) > stikerAudioTTL {
			continue
		}
		cacheAudioStiker.perChat[k] = ent
	}
}

func simpanCacheAudioStikerDiskLocked() {
	path := pathCacheAudioStiker
	if path == "" {
		return
	}
	nowTime := time.Now()
	for k, ent := range cacheAudioStiker.perChat {
		if nowTime.Sub(ent.DisimpanPada) > stikerAudioTTL {
			delete(cacheAudioStiker.perChat, k)
		}
	}
	data, err := json.Marshal(cacheAudioStiker.perChat)
	if err != nil {
		if logger != nil {
			logger.Warnf("gagal encode cache audio stiker: %v", err)
		}
		return
	}
	if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
		if logger != nil {
			logger.Warnf("gagal membuat direktori cache audio stiker: %v", err)
		}
		return
	}
	tmpPath := path + ".tmp"
	if err := os.WriteFile(tmpPath, data, 0600); err != nil {
		if logger != nil {
			logger.Warnf("gagal menulis cache audio stiker sementara: %v", err)
		}
		return
	}
	if err := os.Rename(tmpPath, path); err != nil {
		_ = os.Remove(tmpPath)
		if logger != nil {
			logger.Warnf("gagal mengganti file cache audio stiker: %v", err)
		}
	}
}

func simpanAudioStikerChat(chatKey string, data []byte, detik uint32) {
	if chatKey == "" || len(data) == 0 {
		return
	}
	salinan := make([]byte, len(data))
	copy(salinan, data)
	cacheAudioStiker.Lock()
	cacheAudioStiker.perChat[chatKey] = audioStikerTersimpan{
		Data:         salinan,
		Detik:        detik,
		DisimpanPada: time.Now(),
	}
	simpanCacheAudioStikerDiskLocked()
	cacheAudioStiker.Unlock()
}

func ambilAudioStikerChat(chatKey string) (audioStikerTersimpan, bool) {
	if chatKey == "" {
		return audioStikerTersimpan{}, false
	}
	cacheAudioStiker.Lock()
	defer cacheAudioStiker.Unlock()
	ent, ada := cacheAudioStiker.perChat[chatKey]
	if !ada {
		return audioStikerTersimpan{}, false
	}
	if time.Since(ent.DisimpanPada) > stikerAudioTTL {
		delete(cacheAudioStiker.perChat, chatKey)
		simpanCacheAudioStikerDiskLocked()
		return audioStikerTersimpan{}, false
	}
	salinan := make([]byte, len(ent.Data))
	copy(salinan, ent.Data)
	ent.Data = salinan
	return ent, true
}

func hapusAudioStikerChat(chatKey string) bool {
	if chatKey == "" {
		return false
	}
	cacheAudioStiker.Lock()
	defer cacheAudioStiker.Unlock()
	_, ada := cacheAudioStiker.perChat[chatKey]
	delete(cacheAudioStiker.perChat, chatKey)
	if ada {
		simpanCacheAudioStikerDiskLocked()
	}
	return ada
}

type sumberVisual struct {
	jenis    string // "image", "video", "sticker"
	msg      *waE2E.Message
	stanzaID string
	isLottie bool
}

type sumberAudio struct {
	msg        *waE2E.Message
	stanzaID   string
	dariStiker bool
}

func ekstrakSumberVisual(m *waE2E.Message, stanzaID string) (*sumberVisual, bool) {
	m, _ = bukaPembungkus(m, false)
	if m == nil {
		return nil, false
	}
	switch {
	case m.GetImageMessage() != nil:
		return &sumberVisual{jenis: "image", msg: &waE2E.Message{ImageMessage: m.GetImageMessage()}, stanzaID: stanzaID}, true
	case m.GetVideoMessage() != nil:
		return &sumberVisual{jenis: "video", msg: &waE2E.Message{VideoMessage: m.GetVideoMessage()}, stanzaID: stanzaID}, true
	case m.GetStickerMessage() != nil:
		st := m.GetStickerMessage()
		return &sumberVisual{jenis: "sticker", msg: &waE2E.Message{StickerMessage: st}, stanzaID: stanzaID, isLottie: st.GetIsLottie()}, true
	case m.GetDocumentMessage() != nil:
		doc := m.GetDocumentMessage()
		mime := strings.ToLower(doc.GetMimetype())
		if mime == "image/gif" || strings.HasPrefix(mime, "video/") {
			return &sumberVisual{jenis: "video", msg: &waE2E.Message{DocumentMessage: doc}, stanzaID: stanzaID}, true
		}
		if strings.HasPrefix(mime, "image/") {
			return &sumberVisual{jenis: "image", msg: &waE2E.Message{DocumentMessage: doc}, stanzaID: stanzaID}, true
		}
	}
	return nil, false
}

func ekstrakSumberAudio(m *waE2E.Message, stanzaID string) (*sumberAudio, bool) {
	m, _ = bukaPembungkus(m, false)
	if m == nil {
		return nil, false
	}
	switch {
	case m.GetAudioMessage() != nil:
		return &sumberAudio{msg: &waE2E.Message{AudioMessage: m.GetAudioMessage()}, stanzaID: stanzaID}, true
	case m.GetDocumentMessage() != nil:
		doc := m.GetDocumentMessage()
		if strings.HasPrefix(strings.ToLower(doc.GetMimetype()), "audio/") {
			return &sumberAudio{msg: &waE2E.Message{DocumentMessage: doc}, stanzaID: stanzaID}, true
		}
	case m.GetVideoMessage() != nil:
		return &sumberAudio{msg: &waE2E.Message{VideoMessage: m.GetVideoMessage()}, stanzaID: stanzaID}, true
	case m.GetStickerMessage() != nil && m.GetStickerMessage().GetAudioMessage() != nil:
		return &sumberAudio{
			msg:        &waE2E.Message{AudioMessage: m.GetStickerMessage().GetAudioMessage()},
			stanzaID:   stanzaID,
			dariStiker: true,
		}, true
	}
	return nil, false
}

func unduhMediaDenganFallback(chatKey string, msg *waE2E.Message, stanzaID string, dariStikerAudio bool) ([]byte, error) {
	if msg == nil {
		return nil, errors.New("media tidak tersedia")
	}
	if panjangMedia(msg) > stikerMaksInputByte {
		return nil, errors.New("ukuran media melebihi batas 16 MB")
	}
	data, err := unduhMedia(msg)
	if err == nil && len(data) > 0 {
		return data, nil
	}
	if stanzaID != "" && chatKey != "" {
		if p, ada := cariTerakhirByID(chatKey, stanzaID); ada && p.Raw != nil {
			cand := p.Raw
			if dariStikerAudio {
				unwrapped, _ := bukaPembungkus(cand, false)
				if unwrapped != nil && unwrapped.GetStickerMessage() != nil && unwrapped.GetStickerMessage().GetAudioMessage() != nil {
					cand = &waE2E.Message{AudioMessage: unwrapped.GetStickerMessage().GetAudioMessage()}
				}
			}
			if panjangMedia(cand) > stikerMaksInputByte {
				return nil, errors.New("ukuran media melebihi batas 16 MB")
			}
			if d2, err2 := unduhMedia(cand); err2 == nil && len(d2) > 0 {
				return d2, nil
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return nil, errors.New("media kosong")
}

func tanganiStikerAudio(chat types.JID, arg string, pesan *waE2E.Message) {
	opsi := parseOpsiStikerAudio(arg)
	chatKey := kunciChatJID(chat)

	switch opsi.Subcmd {
	case "help":
		kirimBalasan(chat, teksBantuanStikerAudio())
		return
	case "reset":
		if hapusAudioStikerChat(chatKey) {
			kirimBalasan(chat, "Audio stiker tersimpan untuk chat ini sudah dihapus.")
		} else {
			kirimBalasan(chat, "Tidak ada audio stiker tersimpan di chat ini.")
		}
		return
	case "audio":
		var src *sumberAudio
		if sa, ok := ekstrakSumberAudio(pesan, ""); ok {
			src = sa
		} else if quoted, stanzaID, _ := ambilQuoted(pesan); quoted != nil {
			if sa, ok := ekstrakSumberAudio(quoted, stanzaID); ok {
				src = sa
			}
		}
		if src == nil {
			kirimBalasan(chat, "Reply pesan suara (VN), file audio, video bersuara, atau stiker audio dengan `/sa audio`.")
			return
		}
		if !acquireSemStiker(chat) {
			return
		}
		defer func() { <-semStikerAudio }()

		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()

		raw, err := unduhMediaDenganFallback(chatKey, src.msg, src.stanzaID, src.dariStiker)
		if err != nil {
			kirimBalasan(chat, "Gagal mengunduh audio: "+pesanErrMedia(err))
			return
		}
		dir, err := os.MkdirTemp("", "wabot-stiker-aud-*")
		if err != nil {
			kirimBalasan(chat, "Gagal menyiapkan folder kerja: "+err.Error())
			return
		}
		defer os.RemoveAll(dir)

		ogg, detik, err := konversiAudioOpus(ctx, dir, raw, stikerMaksDurasi)
		if err != nil {
			kirimBalasan(chat, "Gagal memproses audio: "+err.Error())
			return
		}
		simpanAudioStikerChat(chatKey, ogg, detik)
		kirimBalasan(chat, fmt.Sprintf("Audio disimpan (%d detik, berlaku 7 hari, tersimpan meski bot restart). Sekarang kirim atau reply foto/video/stiker dengan `/sa`.", detik))
		return
	}

	var vis *sumberVisual
	var audReply *sumberAudio

	if sv, ok := ekstrakSumberVisual(pesan, ""); ok {
		vis = sv
		if quoted, stanzaID, _ := ambilQuoted(pesan); quoted != nil {
			if sa, ok := ekstrakSumberAudio(quoted, stanzaID); ok {
				audReply = sa
			}
		}
	} else if quoted, stanzaID, _ := ambilQuoted(pesan); quoted != nil {
		if sv, ok := ekstrakSumberVisual(quoted, stanzaID); ok {
			vis = sv
		}
	}

	if vis == nil {
		kirimBalasan(chat, teksBantuanStikerAudio())
		return
	}
	if vis.isLottie {
		kirimBalasan(chat, "Stiker Lottie belum didukung untuk stiker audio.")
		return
	}

	var (
		audSumber     *sumberAudio
		audTersimpan  audioStikerTersimpan
		pakaiTersimpan bool
		ekstrakDariVid bool
	)
	switch {
	case audReply != nil:
		audSumber = audReply
	case !opsi.AudioAsli:
		if cached, ok := ambilAudioStikerChat(chatKey); ok {
			audTersimpan = cached
			pakaiTersimpan = true
		}
	}
	if audSumber == nil && !pakaiTersimpan {
		if vis.jenis == "video" {
			ekstrakDariVid = true
		} else if vis.jenis == "sticker" && vis.msg.GetStickerMessage().GetAudioMessage() != nil {
			audSumber = &sumberAudio{
				msg:        &waE2E.Message{AudioMessage: vis.msg.GetStickerMessage().GetAudioMessage()},
				stanzaID:   vis.stanzaID,
				dariStiker: true,
			}
		} else {
			kirimBalasan(chat, "Media ini belum punya sumber suara. Kirim/reply video bersuara dengan `/sa`, atau simpan audio dulu via `/sa audio` (atau reply audio sambil kirim foto/video dengan caption `/sa`).")
			return
		}
	}

	if !acquireSemStiker(chat) {
		return
	}
	defer func() { <-semStikerAudio }()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	visRaw, err := unduhMediaDenganFallback(chatKey, vis.msg, vis.stanzaID, false)
	if err != nil {
		kirimBalasan(chat, "Gagal mengunduh media: "+pesanErrMedia(err))
		return
	}

	var audRaw []byte
	if audSumber != nil {
		audRaw, err = unduhMediaDenganFallback(chatKey, audSumber.msg, audSumber.stanzaID, audSumber.dariStiker)
		if err != nil {
			kirimBalasan(chat, "Gagal mengunduh audio: "+pesanErrMedia(err))
			return
		}
	}

	dir, err := os.MkdirTemp("", "wabot-stiker-*")
	if err != nil {
		kirimBalasan(chat, "Gagal menyiapkan folder kerja: "+err.Error())
		return
	}
	defer os.RemoveAll(dir)

	pack, author := opsi.meta()
	var (
		webpBytes  []byte
		isAnimated bool
		durasiVid  float64
	)

	switch vis.jenis {
	case "sticker":
		wp, errWP := inspeksiWebP(visRaw)
		if errWP == nil && !opsi.CustomMeta {
			if exifMeta, errExif := bacaExifWebP(visRaw); errExif == nil {
				if pName, ok := exifMeta["sticker-pack-name"].(string); ok && strings.TrimSpace(pName) != "" {
					pack = pName
					if pAuth, okA := exifMeta["sticker-pack-publisher"].(string); okA {
						author = pAuth
					}
				}
			}
		}
		if errWP == nil && wp.Width == stikerUkuran && wp.Height == stikerUkuran &&
			((wp.Animated && len(visRaw) <= stikerMaksAnimasi) || (!wp.Animated && len(visRaw) <= stikerMaksStatis)) {
			webpBytes = visRaw
			isAnimated = wp.Animated
			if wp.DurationMs > 0 {
				durasiVid = float64(wp.DurationMs) / 1000.0
			}
		} else if errWP == nil && wp.Animated {
			webpBytes, isAnimated, durasiVid, err = konversiVideoWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
		} else {
			webpBytes, err = konversiGambarWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
			isAnimated = false
		}
	case "image":
		webpBytes, err = konversiGambarWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
		isAnimated = false
	case "video":
		webpBytes, isAnimated, durasiVid, err = konversiVideoWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
	}
	if err != nil {
		kirimBalasan(chat, "Gagal membuat stiker: "+err.Error())
		return
	}

	var (
		oggBytes   []byte
		detikAudio uint32
	)
	switch {
	case pakaiTersimpan:
		oggBytes = audTersimpan.Data
		detikAudio = audTersimpan.Detik
	case ekstrakDariVid:
		durTarget := stikerMaksDurasi
		if durasiVid > 0 && durasiVid < durTarget {
			durTarget = durasiVid
		}
		oggBytes, detikAudio, err = konversiAudioOpus(ctx, dir, visRaw, durTarget)
		if err != nil {
			if strings.Contains(err.Error(), "tidak memiliki trek audio") {
				kirimBalasan(chat, "Video ini tidak memiliki audio. Reply voice note/audio dengan `/sa audio` terlebih dahulu, atau kirim video yang bersuara.")
				return
			}
			kirimBalasan(chat, "Gagal mengekstrak audio video: "+err.Error())
			return
		}
	default:
		oggBytes, detikAudio, err = konversiAudioOpus(ctx, dir, audRaw, stikerMaksDurasi)
		if err != nil {
			kirimBalasan(chat, "Gagal mengonversi audio: "+err.Error())
			return
		}
	}

	webpFinal, err := siapkanWebPStikerAudio(webpBytes, pack, author, oggBytes, detikAudio)
	if err == nil && len(webpFinal) > stikerMaksAnimasi && vis.jenis == "sticker" {
		if isAnimated {
			webpBytes, _, _, err = konversiVideoWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
		} else {
			webpBytes, err = konversiGambarWebP(ctx, dir, visRaw, opsi.Utuh, pack, author)
		}
		if err == nil {
			webpFinal, err = siapkanWebPStikerAudio(webpBytes, pack, author, oggBytes, detikAudio)
		}
	}
	if err != nil {
		kirimBalasan(chat, "Gagal menyiapkan stiker audio: "+err.Error())
		return
	}
	if len(webpFinal) > stikerMaksAnimasi {
		kirimBalasan(chat, "Gagal menyiapkan stiker audio: ukuran stiker melebihi 500 KB setelah metadata")
		return
	}

	if err := kirimStikerAudio(ctx, chat, webpFinal, true, oggBytes, detikAudio); err != nil {
		logger.Errorf("gagal mengirim stiker audio: %v", err)
		kirimBalasan(chat, "Gagal mengirim stiker audio: "+err.Error())
	}
}

func acquireSemStiker(chat types.JID) bool {
	select {
	case semStikerAudio <- struct{}{}:
		return true
	default:
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		select {
		case semStikerAudio <- struct{}{}:
			return true
		case <-ctx.Done():
			kirimBalasan(chat, "Bot sedang sibuk mengonversi stiker lain, coba lagi beberapa detik.")
			return false
		}
	}
}

func kirimStikerAudio(ctx context.Context, chat types.JID, webpBytes []byte, isAnimated bool, oggBytes []byte, detikAudio uint32) error {
	if waClient == nil {
		return errors.New("klien WhatsApp belum siap")
	}
	upSticker, err := waClient.Upload(ctx, webpBytes, whatsmeow.MediaImage)
	if err != nil {
		return fmt.Errorf("unggah stiker: %w", err)
	}
	upAudio, err := waClient.Upload(ctx, oggBytes, whatsmeow.MediaAudio)
	if err != nil {
		return fmt.Errorf("unggah audio: %w", err)
	}
	sidecar, err := buatStreamingSidecarAudio(oggBytes, upAudio.MediaKey, upAudio.FileEncSHA256)
	if err != nil {
		return fmt.Errorf("sidecar audio: %w", err)
	}
	msg := bangunPesanStikerAudio(upSticker, upAudio, sidecar, isAnimated, detikAudio, time.Now())
	_, err = kirimPesanWA(ctx, chat, msg)
	return err
}

func bangunPesanStikerAudio(
	upSticker whatsmeow.UploadResponse,
	upAudio whatsmeow.UploadResponse,
	sidecar []byte,
	isAnimated bool,
	detikAudio uint32,
	now time.Time,
) *waE2E.Message {
	if detikAudio == 0 {
		detikAudio = 1
	}
	mediaTs := now.Unix()
	sentTsMs := now.UnixMilli()

	audioMsg := &waE2E.AudioMessage{
		URL:               proto.String(upAudio.URL),
		DirectPath:        proto.String(upAudio.DirectPath),
		MediaKey:          upAudio.MediaKey,
		FileEncSHA256:     upAudio.FileEncSHA256,
		FileSHA256:        upAudio.FileSHA256,
		FileLength:        proto.Uint64(upAudio.FileLength),
		MediaKeyTimestamp: proto.Int64(mediaTs),
		Mimetype:          proto.String("audio/ogg; codecs=opus"),
		Seconds:           proto.Uint32(detikAudio),
		PTT:               proto.Bool(false),
		StreamingSidecar:  sidecar,
	}

	stickerMsg := &waE2E.StickerMessage{
		URL:               proto.String(upSticker.URL),
		DirectPath:        proto.String(upSticker.DirectPath),
		MediaKey:          upSticker.MediaKey,
		FileEncSHA256:     upSticker.FileEncSHA256,
		FileSHA256:        upSticker.FileSHA256,
		FileLength:        proto.Uint64(upSticker.FileLength),
		MediaKeyTimestamp: proto.Int64(mediaTs),
		Mimetype:          proto.String("image/webp"),
		Width:             proto.Uint32(stikerUkuran),
		Height:            proto.Uint32(stikerUkuran),
		IsAnimated:        proto.Bool(isAnimated),
		StickerSentTS:     proto.Int64(sentTsMs),
		IsAvatar:          proto.Bool(false),
		IsAiSticker:       proto.Bool(false),
		IsLottie:          proto.Bool(false),
		Audio:             &waE2E.StickerMessage_AudioMessage{AudioMessage: audioMsg},
	}

	return &waE2E.Message{
		AudioStickerMessage: &waE2E.FutureProofMessage{
			Message: &waE2E.Message{
				StickerMessage: stickerMsg,
			},
		},
	}
}

func buatStreamingSidecarAudio(plaintext, mediaKey, fileEncSHA256 []byte) ([]byte, error) {
	if len(mediaKey) != 32 {
		return nil, errors.New("mediaKey audio tidak valid")
	}
	expanded := hkdfutil.SHA256(mediaKey, nil, []byte(whatsmeow.MediaAudio), 112)
	iv := expanded[:16]
	cipherKey := expanded[16:48]
	macKey := expanded[48:80]

	ciphertext, err := cbcutil.Encrypt(cipherKey, iv, plaintext)
	if err != nil {
		return nil, fmt.Errorf("enkripsi audio gagal: %w", err)
	}

	h := hmac.New(sha256.New, macKey)
	h.Write(iv)
	h.Write(ciphertext)
	dataToUpload := append(ciphertext, h.Sum(nil)[:10]...)

	sum := sha256.Sum256(dataToUpload)
	if len(fileEncSHA256) != len(sum) || subtle.ConstantTimeCompare(sum[:], fileEncSHA256) != 1 {
		return nil, errors.New("hash audio terenkripsi tidak cocok dengan respons upload")
	}

	const chunkSize = 64 * 1024
	buf := make([]byte, chunkSize+aes.BlockSize)
	filled := copy(buf, iv)
	r := bytes.NewReader(dataToUpload)
	mac := hmac.New(sha256.New, macKey)
	var sidecar []byte
	for {
		n, readErr := io.ReadFull(r, buf[filled:])
		if readErr != nil && !errors.Is(readErr, io.EOF) && !errors.Is(readErr, io.ErrUnexpectedEOF) {
			return nil, fmt.Errorf("gagal membaca buffer sidecar: %w", readErr)
		}
		if n == 0 && len(sidecar) > 0 {
			return sidecar, nil
		}
		filled += n
		mac.Reset()
		mac.Write(buf[:filled])
		sidecar = append(sidecar, mac.Sum(nil)[:10]...)
		if readErr != nil {
			return sidecar, nil
		}
		filled = copy(buf, buf[chunkSize:])
	}
}

type infoProbe struct {
	HasVideo    bool
	HasAudio    bool
	DurationSec float64
	Width       int
	Height      int
	FPS         float64
}

func pathFFmpeg() string  { return getenv("FFMPEG_PATH", "ffmpeg") }
func pathFFprobe() string { return getenv("FFPROBE_PATH", "ffprobe") }

func execFFmpeg(ctx context.Context, args ...string) (string, error) {
	fullArgs := append([]string{"-hide_banner", "-nostdin", "-y"}, args...)
	cmd := exec.CommandContext(ctx, pathFFmpeg(), fullArgs...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return "", errors.New("ffmpeg tidak ditemukan di server (PATH)")
		}
		msg := strings.TrimSpace(stderr.String())
		if len(msg) > 300 {
			msg = msg[len(msg)-300:]
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("ffmpeg gagal: %s", msg)
	}
	return stderr.String(), nil
}

func probeMedia(ctx context.Context, path string) (infoProbe, error) {
	cmd := exec.CommandContext(ctx, pathFFprobe(),
		"-v", "error",
		"-show_entries", "format=duration:stream=codec_type,width,height,avg_frame_rate",
		"-of", "json",
		path,
	)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return infoProbe{}, errors.New("ffprobe tidak ditemukan di server (PATH)")
		}
		return infoProbe{}, errors.New("file media tidak dapat dibaca atau format tidak didukung")
	}

	var parsed struct {
		Streams []struct {
			CodecType    string `json:"codec_type"`
			Width        int    `json:"width"`
			Height       int    `json:"height"`
			AvgFrameRate string `json:"avg_frame_rate"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &parsed); err != nil {
		return infoProbe{}, fmt.Errorf("gagal membaca info media: %w", err)
	}

	var info infoProbe
	if d, err := strconv.ParseFloat(parsed.Format.Duration, 64); err == nil && d > 0 && !math.IsNaN(d) && !math.IsInf(d, 0) {
		info.DurationSec = d
	}
	for _, s := range parsed.Streams {
		switch s.CodecType {
		case "video":
			if !info.HasVideo {
				info.HasVideo = true
				info.Width = s.Width
				info.Height = s.Height
				if numStr, denStr, ok := strings.Cut(s.AvgFrameRate, "/"); ok {
					num, errN := strconv.ParseFloat(numStr, 64)
					den, errD := strconv.ParseFloat(denStr, 64)
					if errN == nil && errD == nil && den > 0 && num > 0 {
						fps := num / den
						if fps > 0 && fps < 1000 {
							info.FPS = fps
						}
					}
				}
			}
		case "audio":
			info.HasAudio = true
		}
	}
	return info, nil
}

func konversiAudioOpus(ctx context.Context, dir string, input []byte, durasiMaks float64) ([]byte, uint32, error) {
	if len(input) == 0 {
		return nil, 0, errors.New("data audio kosong")
	}
	inPath := filepath.Join(dir, fmt.Sprintf("aud_in_%d", time.Now().UnixNano()))
	outPath := filepath.Join(dir, fmt.Sprintf("aud_out_%d.ogg", time.Now().UnixNano()))
	if err := os.WriteFile(inPath, input, 0600); err != nil {
		return nil, 0, err
	}

	info, err := probeMedia(ctx, inPath)
	if err != nil {
		return nil, 0, err
	}
	if !info.HasAudio {
		return nil, 0, errors.New("media tidak memiliki trek audio")
	}

	dur := durasiMaks
	if dur <= 0 || dur > stikerMaksDurasi {
		dur = stikerMaksDurasi
	}
	if info.DurationSec > 0 && info.DurationSec < dur {
		dur = info.DurationSec
	}

	args := []string{
		"-loglevel", "error",
		"-t", fmt.Sprintf("%.3f", dur),
		"-i", inPath,
		"-map", "0:a:0",
		"-vn", "-sn", "-dn",
		"-ac", "1", "-ar", "48000",
	}
	if dur > 0.3 {
		fadeOutStart := math.Max(0, dur-0.12)
		args = append(args, "-af", fmt.Sprintf("afade=t=in:d=0.02,afade=t=out:st=%.3f:d=0.12", fadeOutStart))
	}
	args = append(args,
		"-c:a", "libopus", "-b:a", "64k", "-application", "audio",
		"-map_metadata", "-1", "-f", "ogg", outPath,
	)

	if _, err := execFFmpeg(ctx, args...); err != nil {
		return nil, 0, err
	}

	outBytes, err := os.ReadFile(outPath)
	if err != nil {
		return nil, 0, err
	}
	if len(outBytes) == 0 {
		return nil, 0, errors.New("hasil konversi audio kosong")
	}
	if len(outBytes) > stikerMaksAudioByte {
		return nil, 0, errors.New("ukuran audio setelah konversi melebihi batas 256 KB")
	}

	outDur := dur
	if outInfo, errProbe := probeMedia(ctx, outPath); errProbe == nil && outInfo.DurationSec > 0 {
		outDur = outInfo.DurationSec
	}
	detik := uint32(math.Ceil(outDur))
	if detik < 1 {
		detik = 1
	}
	return outBytes, detik, nil
}

func konversiGambarWebP(ctx context.Context, dir string, input []byte, utuh bool, pack, author string) ([]byte, error) {
	if len(input) == 0 {
		return nil, errors.New("data gambar kosong")
	}
	inPath := filepath.Join(dir, fmt.Sprintf("img_in_%d", time.Now().UnixNano()))
	outPath := filepath.Join(dir, fmt.Sprintf("img_out_%d.webp", time.Now().UnixNano()))
	if err := os.WriteFile(inPath, input, 0600); err != nil {
		return nil, err
	}

	info, err := probeMedia(ctx, inPath)
	if err != nil {
		return nil, err
	}
	if !info.HasVideo {
		return nil, errors.New("tidak ditemukan gambar pada file ini")
	}

	var filter string
	if utuh {
		filter = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:flags=lanczos,format=rgba,pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black@0,setsar=1", stikerUkuran, stikerUkuran, stikerUkuran, stikerUkuran)
	} else {
		filter = fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase:flags=lanczos,crop=%d:%d,setsar=1", stikerUkuran, stikerUkuran, stikerUkuran, stikerUkuran)
	}

	for _, q := range []int{80, 65, 50, 35, 20} {
		if _, err := execFFmpeg(ctx,
			"-loglevel", "error",
			"-i", inPath,
			"-frames:v", "1",
			"-vf", filter,
			"-c:v", "libwebp",
			"-quality", strconv.Itoa(q),
			"-compression_level", "6",
			"-f", "webp",
			outPath,
		); err != nil {
			return nil, err
		}
		raw, err := os.ReadFile(outPath)
		if err != nil {
			return nil, err
		}
		final, err := sisipkanExifWebP(raw, pack, author, "")
		if err != nil {
			return nil, err
		}
		if len(final) <= stikerMaksStatis {
			return final, nil
		}
	}
	return nil, errors.New("ukuran stiker gambar melebihi batas 100 KB")
}

type tanggaVideo struct {
	fps     int
	quality int
	detail  int
}

var tanggaKualitasVideo = []tanggaVideo{
	{15, 60, 512},
	{12, 50, 512},
	{10, 45, 448},
	{10, 35, 384},
	{8, 30, 320},
	{6, 25, 256},
	{5, 20, 192},
}

func filterFramingVideo(utuh bool, fps int) string {
	var parts []string
	if fps > 0 {
		parts = append(parts, fmt.Sprintf("fps=%d", fps))
	}
	if utuh {
		parts = append(parts, fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=lanczos", stikerUkuran, stikerUkuran))
	} else {
		parts = append(parts,
			fmt.Sprintf("scale=%d:%d:force_original_aspect_ratio=increase:flags=lanczos", stikerUkuran, stikerUkuran),
			fmt.Sprintf("crop=%d:%d", stikerUkuran, stikerUkuran),
		)
	}
	parts = append(parts, "setsar=1")
	return strings.Join(parts, ",")
}

func filterTanggaVideo(utuh bool, t tanggaVideo, w, h int, prefix string) string {
	var parts []string
	if prefix != "" {
		parts = append(parts, prefix)
	}
	parts = append(parts, fmt.Sprintf("fps=%d", t.fps))
	if t.detail < stikerUkuran {
		dw := int(math.Max(2, math.Round(float64(w)*float64(t.detail)/float64(stikerUkuran)/2)*2))
		dh := int(math.Max(2, math.Round(float64(h)*float64(t.detail)/float64(stikerUkuran)/2)*2))
		parts = append(parts,
			fmt.Sprintf("scale=%d:%d:flags=area", dw, dh),
			fmt.Sprintf("scale=%d:%d:flags=bicubic", w, h),
		)
	}
	if utuh {
		parts = append(parts,
			"format=rgba",
			fmt.Sprintf("pad=%d:%d:(ow-iw)/2:(oh-ih)/2:color=black@0", stikerUkuran, stikerUkuran),
			"format=yuva420p",
		)
	} else {
		parts = append(parts, "format=yuv420p")
	}
	return strings.Join(parts, ",")
}

func encodeWebPAnimasi(ctx context.Context, srcPath, outPath, filter string, quality int) (int, error) {
	if _, err := execFFmpeg(ctx,
		"-loglevel", "error",
		"-i", srcPath,
		"-an",
		"-vf", filter,
		"-c:v", "libwebp_anim",
		"-lossless", "0",
		"-quality", strconv.Itoa(quality),
		"-compression_level", "4",
		"-loop", "0",
		"-f", "webp",
		outPath,
	); err != nil {
		return 0, err
	}
	st, err := os.Stat(outPath)
	if err != nil {
		return 0, err
	}
	return int(st.Size()), nil
}

func konversiVideoWebP(ctx context.Context, dir string, input []byte, utuh bool, pack, author string) ([]byte, bool, float64, error) {
	if len(input) == 0 {
		return nil, false, 0, errors.New("data video kosong")
	}
	inPath := filepath.Join(dir, fmt.Sprintf("vid_in_%d", time.Now().UnixNano()))
	basePath := filepath.Join(dir, fmt.Sprintf("vid_base_%d.mkv", time.Now().UnixNano()))
	if err := os.WriteFile(inPath, input, 0600); err != nil {
		return nil, false, 0, err
	}

	info, err := probeMedia(ctx, inPath)
	if err != nil {
		return nil, false, 0, err
	}
	if !info.HasVideo {
		return nil, false, 0, errors.New("tidak ditemukan trek video pada file ini")
	}

	durasi := stikerMaksDurasi
	if info.DurationSec > 0 && info.DurationSec < durasi {
		durasi = info.DurationSec
	}
	if durasi < 0.2 {
		return nil, false, 0, errors.New("video terlalu pendek (minimal 0.2 detik)")
	}

	baseFps := 15
	if info.FPS > 0 && info.FPS < 15 {
		baseFps = int(math.Max(1, math.Round(info.FPS)))
	}

	if _, err := execFFmpeg(ctx,
		"-loglevel", "error",
		"-t", fmt.Sprintf("%.3f", durasi),
		"-i", inPath,
		"-map", "0:v:0",
		"-an", "-sn", "-dn",
		"-vf", filterFramingVideo(utuh, baseFps),
		"-c:v", "libx264", "-preset", "ultrafast", "-crf", "10", "-pix_fmt", "yuv444p",
		basePath,
	); err != nil {
		return nil, false, 0, err
	}

	baseInfo, err := probeMedia(ctx, basePath)
	if err != nil {
		return nil, false, 0, err
	}
	w, h := baseInfo.Width, baseInfo.Height
	if w <= 0 {
		w = stikerUkuran
	}
	if h <= 0 {
		h = stikerUkuran
	}

	batas := stikerMaksAnimasi - stikerCadanganExif
	first := 0
	if durasi > 3.0 {
		win := 0.5
		mid := durasi/2.0 - win/2.0
		end := durasi - win
		selectExpr := fmt.Sprintf("select='between(t,0,%.2f)+between(t,%.2f,%.2f)+between(t,%.2f,%.2f)',setpts=N/%d/TB", win, mid, mid+win, end, durasi, baseFps)
		muat := func(idx int) bool {
			samplePath := filepath.Join(dir, fmt.Sprintf("sample_%d.webp", idx))
			sz, errS := encodeWebPAnimasi(ctx, basePath, samplePath, filterTanggaVideo(utuh, tanggaKualitasVideo[idx], w, h, selectExpr), tanggaKualitasVideo[idx].quality)
			if errS != nil {
				return false
			}
			est := float64(sz) * durasi / (3.0 * win)
			return est <= float64(batas)*0.85
		}
		if muat(0) {
			first = 0
		} else if muat(3) {
			if muat(1) {
				first = 1
			} else if muat(2) {
				first = 2
			} else {
				first = 3
			}
		} else if muat(4) {
			first = 4
		} else if muat(5) {
			first = 5
		} else {
			first = 6
		}
	}

	var chosen []byte
	for i := first; i < len(tanggaKualitasVideo); i++ {
		step := tanggaKualitasVideo[i]
		outPath := filepath.Join(dir, fmt.Sprintf("vid_out_%d.webp", i))
		sz, errE := encodeWebPAnimasi(ctx, basePath, outPath, filterTanggaVideo(utuh, step, w, h, ""), step.quality)
		if errE != nil {
			return nil, false, 0, errE
		}
		if sz <= batas {
			raw, errR := os.ReadFile(outPath)
			if errR != nil {
				return nil, false, 0, errR
			}
			chosen = raw
			break
		}
	}
	if len(chosen) == 0 {
		return nil, false, 0, errors.New("ukuran stiker animasi melebihi 500 KB, coba potong video lebih pendek")
	}

	wp, err := inspeksiWebP(chosen)
	if err != nil {
		return nil, false, 0, err
	}
	if !wp.Animated || wp.Frames < 2 {
		// Video hanya punya 1 frame / diam: fallback ke stiker statis.
		staticBytes, errS := konversiGambarWebP(ctx, dir, input, utuh, pack, author)
		if errS != nil {
			return nil, false, 0, errS
		}
		return staticBytes, false, durasi, nil
	}

	final, err := sisipkanExifWebP(chosen, pack, author, "")
	if err != nil {
		return nil, false, 0, err
	}
	if len(final) > stikerMaksAnimasi {
		return nil, false, 0, errors.New("ukuran stiker animasi melebihi 500 KB setelah metadata")
	}
	if wp.DurationMs > 0 {
		durasi = float64(wp.DurationMs) / 1000.0
	}
	return final, true, durasi, nil
}

type infoWebP struct {
	Width      int
	Height     int
	Animated   bool
	Frames     int
	DurationMs int
}

func readUint24LE(b []byte) int {
	return int(b[0]) | int(b[1])<<8 | int(b[2])<<16
}

func writeUint24LE(dst []byte, v int) {
	dst[0] = byte(v)
	dst[1] = byte(v >> 8)
	dst[2] = byte(v >> 16)
}

func inspeksiWebP(data []byte) (infoWebP, error) {
	if len(data) < 20 || string(data[0:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return infoWebP{}, errors.New("bukan file WebP yang valid")
	}
	riffSize := binary.LittleEndian.Uint32(data[4:8])
	if int(riffSize)+8 != len(data) {
		return infoWebP{}, errors.New("ukuran header RIFF WebP tidak konsisten")
	}

	var info infoWebP
	offset := 12
	for offset+8 <= len(data) {
		ctype := string(data[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(data[offset+4 : offset+8]))
		body := offset + 8
		if body+size > len(data) {
			return infoWebP{}, errors.New("chunk WebP terpotong")
		}
		switch ctype {
		case "VP8X":
			if size < 10 {
				return infoWebP{}, errors.New("chunk VP8X tidak valid")
			}
			info.Animated = (data[body] & 0x02) != 0
			info.Width = readUint24LE(data[body+4:body+7]) + 1
			info.Height = readUint24LE(data[body+7:body+10]) + 1
		case "ANMF":
			if size >= 16 {
				info.Frames++
				info.DurationMs += readUint24LE(data[body+12 : body+15])
			}
		case "VP8 ", "VP8L":
			if info.Width == 0 {
				if ctype == "VP8L" && size >= 5 {
					bits := binary.LittleEndian.Uint32(data[body+1 : body+5])
					info.Width = int(bits&0x3fff) + 1
					info.Height = int((bits>>14)&0x3fff) + 1
				} else if ctype == "VP8 " && size >= 10 {
					info.Width = int(binary.LittleEndian.Uint16(data[body+6:body+8])) & 0x3fff
					info.Height = int(binary.LittleEndian.Uint16(data[body+8:body+10])) & 0x3fff
				}
			}
			if !info.Animated && info.Frames == 0 {
				info.Frames = 1
			}
		}
		pad := size % 2
		if body+size+pad > len(data) {
			return infoWebP{}, errors.New("padding chunk WebP melewati batas")
		}
		offset = body + size + pad
	}
	if offset != len(data) {
		return infoWebP{}, errors.New("akhir file WebP tidak konsisten")
	}
	if !info.Animated && info.Frames == 0 {
		info.Frames = 1
	}
	return info, nil
}

func buatChunkRIFF(ctype string, payload []byte) []byte {
	pad := len(payload) % 2
	out := make([]byte, 8+len(payload)+pad)
	copy(out[0:4], ctype)
	binary.LittleEndian.PutUint32(out[4:8], uint32(len(payload)))
	copy(out[8:], payload)
	return out
}

func hitungSoundSHA256(oggBytes []byte) string {
	if len(oggBytes) == 0 {
		return ""
	}
	sum := sha256.Sum256(oggBytes)
	return base64.StdEncoding.EncodeToString(sum[:])
}

func buatPackID(packName, publisher string) string {
	sum := sha256.Sum256([]byte("wa-bot-pack:" + packName + "\x00" + publisher))
	var b [16]byte
	copy(b[:], sum[:16])
	b[6] = (b[6] & 0x0f) | 0x50
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func pastikanWebPAnimasi(webp []byte, durasiMs int) ([]byte, error) {
	info, err := inspeksiWebP(webp)
	if err != nil {
		return nil, err
	}
	if info.Animated && info.Frames >= 1 {
		salinan := make([]byte, len(webp))
		copy(salinan, webp)
		return salinan, nil
	}
	if durasiMs < 1000 {
		durasiMs = 1000
	}
	if durasiMs > 10000 {
		durasiMs = 10000
	}

	var frameChunks [][]byte
	var iccpChunk, exifChunk, xmpChunk []byte
	hasAlpha := false
	hasBitstream := false

	offset := 12
	for offset < len(webp) {
		ctype := string(webp[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(webp[offset+4 : offset+8]))
		end := offset + 8 + size + (size % 2)
		rawChunk := make([]byte, end-offset)
		copy(rawChunk, webp[offset:end])

		switch ctype {
		case "VP8X":
			if size >= 1 && (webp[offset+8]&0x10) != 0 {
				hasAlpha = true
			}
		case "ALPH":
			hasAlpha = true
			frameChunks = append(frameChunks, rawChunk)
		case "VP8L":
			hasAlpha = true
			hasBitstream = true
			frameChunks = append(frameChunks, rawChunk)
		case "VP8 ":
			hasBitstream = true
			frameChunks = append(frameChunks, rawChunk)
		case "ICCP":
			iccpChunk = rawChunk
		case "EXIF":
			exifChunk = rawChunk
		case "XMP ":
			xmpChunk = rawChunk
		}
		offset = end
	}
	if !hasBitstream {
		return nil, errors.New("chunk gambar WebP (VP8/VP8L) tidak ditemukan")
	}

	vp8x := make([]byte, 10)
	vp8x[0] = 0x02 // Animation
	if hasAlpha {
		vp8x[0] |= 0x10
	}
	if len(iccpChunk) > 0 {
		vp8x[0] |= 0x20
	}
	if len(exifChunk) > 0 {
		vp8x[0] |= 0x08
	}
	if len(xmpChunk) > 0 {
		vp8x[0] |= 0x04
	}
	writeUint24LE(vp8x[4:7], info.Width-1)
	writeUint24LE(vp8x[7:10], info.Height-1)
	vp8xChunk := buatChunkRIFF("VP8X", vp8x)

	animChunk := buatChunkRIFF("ANIM", make([]byte, 6))

	frameLen := 0
	for _, fc := range frameChunks {
		frameLen += len(fc)
	}
	anmfPayload := make([]byte, 16+frameLen)
	writeUint24LE(anmfPayload[6:9], info.Width-1)
	writeUint24LE(anmfPayload[9:12], info.Height-1)
	writeUint24LE(anmfPayload[12:15], durasiMs)
	pos := 16
	for _, fc := range frameChunks {
		copy(anmfPayload[pos:], fc)
		pos += len(fc)
	}
	anmfChunk := buatChunkRIFF("ANMF", anmfPayload)

	var outChunks [][]byte
	outChunks = append(outChunks, vp8xChunk)
	if len(iccpChunk) > 0 {
		outChunks = append(outChunks, iccpChunk)
	}
	outChunks = append(outChunks, animChunk, anmfChunk)
	if len(exifChunk) > 0 {
		outChunks = append(outChunks, exifChunk)
	}
	if len(xmpChunk) > 0 {
		outChunks = append(outChunks, xmpChunk)
	}

	bodyLen := 4
	for _, c := range outChunks {
		bodyLen += len(c)
	}
	out := make([]byte, 8+bodyLen)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(bodyLen))
	copy(out[8:12], "WEBP")
	writePos := 12
	for _, c := range outChunks {
		copy(out[writePos:], c)
		writePos += len(c)
	}
	return out, nil
}

func siapkanWebPStikerAudio(webp []byte, pack, author string, oggBytes []byte, detikAudio uint32) ([]byte, error) {
	anim, err := pastikanWebPAnimasi(webp, int(detikAudio)*1000)
	if err != nil {
		return nil, err
	}
	return sisipkanExifWebP(anim, pack, author, hitungSoundSHA256(oggBytes))
}

func sisipkanExifWebP(webp []byte, packName, publisher, soundSHA256 string) ([]byte, error) {
	info, err := inspeksiWebP(webp)
	if err != nil {
		return nil, err
	}
	if packName == "" {
		packName = stikerPackDefault
	}

	meta := struct {
		PackID      string   `json:"sticker-pack-id"`
		PackName    string   `json:"sticker-pack-name"`
		Publisher   string   `json:"sticker-pack-publisher"`
		Emojis      []string `json:"emojis"`
		SoundSHA256 string   `json:"sound-sha256,omitempty"`
	}{
		PackID:      buatPackID(packName, publisher),
		PackName:    packName,
		Publisher:   publisher,
		Emojis:      []string{""},
		SoundSHA256: soundSHA256,
	}
	jsonBytes, err := json.Marshal(meta)
	if err != nil {
		return nil, err
	}

	// Header TIFF little-endian minimal dengan 1 tag (0x5741, UNDEFINED) menunjuk offset 22.
	tiff := []byte{
		0x49, 0x49, 0x2a, 0x00, 0x08, 0x00, 0x00, 0x00,
		0x01, 0x00, 0x41, 0x57, 0x07, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x16, 0x00, 0x00, 0x00,
	}
	binary.LittleEndian.PutUint32(tiff[14:18], uint32(len(jsonBytes)))
	exifPayload := append(tiff, jsonBytes...)
	exifChunk := buatChunkRIFF("EXIF", exifPayload)

	var chunks [][]byte
	hasVP8X := false
	hasAlpha := false
	offset := 12
	for offset < len(webp) {
		ctype := string(webp[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(webp[offset+4 : offset+8]))
		end := offset + 8 + size + (size % 2)
		if ctype == "ALPH" || ctype == "VP8L" {
			hasAlpha = true
		}
		if ctype == "VP8X" {
			hasVP8X = true
		}
		if ctype != "EXIF" {
			c := make([]byte, end-offset)
			copy(c, webp[offset:end])
			chunks = append(chunks, c)
		}
		offset = end
	}

	if !hasVP8X {
		vp8x := make([]byte, 10)
		if hasAlpha {
			vp8x[0] = 0x10
		}
		wMinus1 := info.Width - 1
		hMinus1 := info.Height - 1
		vp8x[4] = byte(wMinus1)
		vp8x[5] = byte(wMinus1 >> 8)
		vp8x[6] = byte(wMinus1 >> 16)
		vp8x[7] = byte(hMinus1)
		vp8x[8] = byte(hMinus1 >> 8)
		vp8x[9] = byte(hMinus1 >> 16)
		vp8xChunk := buatChunkRIFF("VP8X", vp8x)
		chunks = append([][]byte{vp8xChunk}, chunks...)
	}

	// Set flag "has EXIF" (bit 3 = 0x08) pada payload byte 0 dari VP8X.
	chunks[0][8] |= 0x08

	bodyLen := 4 + len(exifChunk)
	for _, c := range chunks {
		bodyLen += len(c)
	}
	out := make([]byte, 8+bodyLen)
	copy(out[0:4], "RIFF")
	binary.LittleEndian.PutUint32(out[4:8], uint32(bodyLen))
	copy(out[8:12], "WEBP")
	pos := 12
	for _, c := range chunks {
		copy(out[pos:], c)
		pos += len(c)
	}
	copy(out[pos:], exifChunk)
	return out, nil
}

func bacaExifWebP(webp []byte) (map[string]any, error) {
	if _, err := inspeksiWebP(webp); err != nil {
		return nil, err
	}
	offset := 12
	for offset+8 <= len(webp) {
		ctype := string(webp[offset : offset+4])
		size := int(binary.LittleEndian.Uint32(webp[offset+4 : offset+8]))
		body := offset + 8
		if ctype == "EXIF" {
			if size < 22 {
				return nil, errors.New("EXIF terlalu pendek")
			}
			var jsonLen int
			if string(webp[body:body+2]) == "MM" {
				jsonLen = int(binary.BigEndian.Uint32(webp[body+14 : body+18]))
			} else {
				jsonLen = int(binary.LittleEndian.Uint32(webp[body+14 : body+18]))
			}
			if jsonLen < 0 || 22+jsonLen > size {
				return nil, errors.New("panjang JSON EXIF tidak valid")
			}
			var out map[string]any
			if err := json.Unmarshal(webp[body+22:body+22+jsonLen], &out); err != nil {
				return nil, err
			}
			return out, nil
		}
		offset = body + size + (size % 2)
	}
	return nil, errors.New("chunk EXIF tidak ditemukan")
}
