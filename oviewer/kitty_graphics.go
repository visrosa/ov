package oviewer

import (
	"bytes"
	"fmt"
	"io"
	"log"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/gdamore/tcell/v3/color"
)

// The kitty graphics protocol displays images with Unicode placeholders.
// An image is transmitted with an escape sequence and a virtual placement,
// and then displayed by the placeholder characters as normal text.
// The image ID is encoded in the foreground color of the placeholder.
// Since the placeholders are text, ov can scroll and redraw them as usual.
// ov only needs to send the transmission to the terminal.
// See https://sw.kovidgoyal.net/kitty/graphics-protocol/#unicode-placeholders

// kittyPlaceholder is the Unicode placeholder character of the kitty graphics protocol.
const kittyPlaceholder = "\U0010EEEE"

// kittyAPCStart and kittyAPCEnd enclose a kitty graphics command.
const (
	kittyAPCStart = "\x1b_G"
	kittyAPCEnd   = "\x1b\\"
)

// kittyKeyMask is the part of the image ID that the foreground color can encode.
const kittyKeyMask = 0xffffff

// kittyImage represents a kitty graphics image.
type kittyImage struct {
	// cmd is the escape sequences that transmit the image and create its virtual placement.
	cmd []byte
	// id is the image ID.
	id uint32
}

// kittyImages holds the kitty graphics images found in the document.
type kittyImages struct {
	// images is a map of image IDs to images.
	images map[uint32]*kittyImage
	// mu controls the mutex.
	mu sync.RWMutex
}

// add adds the kitty graphics images transmitted in the line.
func (k *kittyImages) add(line []byte) {
	if !bytes.Contains(line, []byte(kittyAPCStart)) {
		return
	}
	images := parseKittyGraphics(line)
	if len(images) == 0 {
		return
	}

	k.mu.Lock()
	defer k.mu.Unlock()
	if k.images == nil {
		k.images = make(map[uint32]*kittyImage)
	}
	for _, img := range images {
		// Keep the same image so that it will not be sent again.
		if old, ok := k.images[img.id]; ok && bytes.Equal(old.cmd, img.cmd) {
			continue
		}
		k.images[img.id] = img
	}
}

// match returns the images whose keys are in keys.
func (k *kittyImages) match(keys map[uint32]bool) []*kittyImage {
	k.mu.RLock()
	defer k.mu.RUnlock()
	var images []*kittyImage
	for id, img := range k.images {
		if keys[id&kittyKeyMask] {
			images = append(images, img)
		}
	}
	return images
}

// len returns the number of images.
func (k *kittyImages) len() int {
	k.mu.RLock()
	defer k.mu.RUnlock()
	return len(k.images)
}

// kittySent holds the kitty graphics images sent to the terminal.
type kittySent struct {
	// images is a map of image IDs to the images sent.
	images map[uint32]*kittyImage
	// mu controls the mutex.
	mu sync.Mutex
}

// parseKittyGraphics returns the kitty graphics images transmitted in the line.
// Only the commands needed to display the image with Unicode placeholders are kept.
// Queries, deletions and direct placements are discarded,
// and the responses from the terminal are suppressed.
func parseKittyGraphics(line []byte) []*kittyImage {
	var images []*kittyImage
	var img *kittyImage // the image being transmitted in chunks.
	skip := false       // skip the remaining chunks of a discarded command.
	for {
		start := bytes.Index(line, []byte(kittyAPCStart))
		if start < 0 {
			break
		}
		line = line[start+len(kittyAPCStart):]
		end := bytes.Index(line, []byte(kittyAPCEnd))
		if end < 0 {
			break
		}
		control, payload, _ := bytes.Cut(line[:end], []byte(";"))
		line = line[end+len(kittyAPCEnd):]
		more := kittyValue(control, "m") == "1"

		// Subsequent chunks have only the m and q keys.
		if img != nil || skip {
			if img != nil {
				img.cmd = appendKittyCommand(img.cmd, rewriteKittyControl(control, ""), payload)
				if !more {
					images = append(images, img)
					img = nil
				}
			}
			skip = skip && more
			continue
		}

		id, err := strconv.ParseUint(kittyValue(control, "i"), 10, 32)
		if err != nil || id == 0 || kittyValue(control, "I") != "" {
			skip = more
			continue
		}
		virtual := kittyValue(control, "U") == "1"
		action := kittyValue(control, "a")
		switch {
		case action == "" || action == "t":
			action = "t"
		case action == "T" && !virtual:
			// Transmit only. The placeholders display the image.
			action = "t"
		case action == "T":
		case action == "p" && virtual:
			// A virtual placement of the image transmitted earlier in the line.
			for _, prev := range images {
				if prev.id == uint32(id) {
					prev.cmd = appendKittyCommand(prev.cmd, rewriteKittyControl(control, action), payload)
				}
			}
			continue
		default:
			skip = more
			continue
		}

		cmd := appendKittyCommand(nil, rewriteKittyControl(control, action), payload)
		img = &kittyImage{id: uint32(id), cmd: cmd}
		if !more {
			images = append(images, img)
			img = nil
		}
	}
	return images
}

// kittyValue returns the value of the key in the control data.
func kittyValue(control []byte, key string) string {
	for kv := range bytes.SplitSeq(control, []byte(",")) {
		k, v, _ := bytes.Cut(kv, []byte("="))
		if string(k) == key {
			return string(v)
		}
	}
	return ""
}

// rewriteKittyControl returns the control data with the action replaced
// and the responses suppressed (q=2).
// If action is empty, the action is not changed.
func rewriteKittyControl(control []byte, action string) []byte {
	keys := make([]string, 0, 8)
	for kv := range bytes.SplitSeq(control, []byte(",")) {
		k, _, _ := bytes.Cut(kv, []byte("="))
		switch string(k) {
		case "":
			continue
		case "q":
			continue
		case "a":
			if action != "" {
				keys = append(keys, "a="+action)
				continue
			}
		}
		keys = append(keys, string(kv))
	}
	keys = append(keys, "q=2")
	return []byte(strings.Join(keys, ","))
}

// appendKittyCommand appends a kitty graphics command to dst.
func appendKittyCommand(dst []byte, control []byte, payload []byte) []byte {
	dst = append(dst, kittyAPCStart...)
	dst = append(dst, control...)
	if len(payload) > 0 {
		dst = append(dst, ';')
		dst = append(dst, payload...)
	}
	return append(dst, kittyAPCEnd...)
}

// kittyImageKey returns the part of the image ID encoded in the foreground color.
// 24-bit colors encode 24 bits and 256 colors encode 8 bits.
// The most significant byte encoded in the diacritic is not considered.
func kittyImageKey(fg color.Color) (uint32, bool) {
	if fg.IsRGB() {
		return uint32(fg.Hex()), true
	}
	if fg.Valid() && fg < color.IsValid+256 {
		return uint32(fg - color.IsValid), true
	}
	return 0, false
}

// inheritKittyPlaceholders sets the foreground color of the placeholders without one
// to the color of the last placeholder in the previous line.
// A terminal keeps the color across lines and programs such as kitten icat
// set it only once, but ov parses each line separately.
func (m *Document) inheritKittyPlaceholders(lN int, lc contents) {
	if m.store.images.len() == 0 {
		return
	}
	fg := color.Default
	for i, c := range lc {
		if !strings.HasPrefix(c.str, kittyPlaceholder) || c.style.GetForeground().Valid() {
			continue
		}
		if !fg.Valid() {
			fg = m.lastKittyPlaceholderColor(lN - 1)
			if !fg.Valid() {
				return
			}
		}
		lc[i].style = c.style.Foreground(fg)
	}
}

// lastKittyPlaceholderColor returns the foreground color of the last placeholder in the line.
func (m *Document) lastKittyPlaceholderColor(lN int) color.Color {
	if lN < 0 {
		return color.Default
	}
	lineC := m.getLineC(lN)
	for _, c := range slices.Backward(lineC.lc) {
		if strings.HasPrefix(c.str, kittyPlaceholder) {
			return c.style.GetForeground()
		}
	}
	return color.Default
}

// sendKittyImages sends the kitty graphics images displayed on the screen to the terminal.
// The images are sent before the screen is shown so that the placeholders display them.
func (root *Root) sendKittyImages() {
	images := &root.Doc.store.images
	if images.len() == 0 {
		return
	}
	keys := root.kittyPlaceholderKeys()
	if len(keys) == 0 {
		return
	}
	tty, ok := root.Screen.Tty()
	if !ok {
		return
	}
	root.writeKittyImages(tty, images, keys)
}

// kittyPlaceholderKeys returns the image keys of the placeholders on the screen.
func (root *Root) kittyPlaceholderKeys() map[uint32]bool {
	keys := make(map[uint32]bool)
	width, height := root.Screen.Size()
	for y := range height {
		for x := range width {
			str, style, _ := root.Screen.Get(x, y)
			if !strings.HasPrefix(str, kittyPlaceholder) {
				continue
			}
			if key, ok := kittyImageKey(style.GetForeground()); ok {
				keys[key] = true
			}
		}
	}
	return keys
}

// writeKittyImages writes the images that match the keys and have not been sent yet.
func (root *Root) writeKittyImages(w io.Writer, images *kittyImages, keys map[uint32]bool) {
	sent := &root.kittySent
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if sent.images == nil {
		sent.images = make(map[uint32]*kittyImage)
	}
	for _, img := range images.match(keys) {
		if sent.images[img.id] == img {
			continue
		}
		if _, err := w.Write(img.cmd); err != nil {
			log.Printf("kitty graphics: %v", err)
			return
		}
		sent.images[img.id] = img
	}
}

// deleteKittyImages deletes the kitty graphics images sent to the terminal.
func (root *Root) deleteKittyImages() {
	sent := &root.kittySent
	sent.mu.Lock()
	defer sent.mu.Unlock()
	if len(sent.images) == 0 {
		return
	}
	tty, ok := root.Screen.Tty()
	if !ok {
		return
	}
	for id := range sent.images {
		fmt.Fprintf(tty, "%sa=d,d=I,i=%d,q=2%s", kittyAPCStart, id, kittyAPCEnd)
	}
	clear(sent.images)
}
