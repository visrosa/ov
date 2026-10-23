package oviewer

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/gdamore/tcell/v3"
	"github.com/gdamore/tcell/v3/color"
)

func Test_parseKittyGraphics(t *testing.T) {
	type want struct {
		id  uint32
		cmd string
	}
	tests := []struct {
		name string
		line string
		want []want
	}{
		{
			name: "virtual placement",
			line: "\x1b_Ga=T,q=2,f=100,U=1,c=4,r=2,i=42;AAAA\x1b\\\x1b[38;5;42m\U0010EEEE\x1b[39m\n",
			want: []want{
				{id: 42, cmd: "\x1b_Ga=T,f=100,U=1,c=4,r=2,i=42,q=2;AAAA\x1b\\"},
			},
		},
		{
			name: "direct placement is transmitted only",
			line: "\x1b_Ga=T,f=100,i=7;AAAA\x1b\\\n",
			want: []want{
				{id: 7, cmd: "\x1b_Ga=t,f=100,i=7,q=2;AAAA\x1b\\"},
			},
		},
		{
			name: "default action",
			line: "\x1b_Gf=100,q=0,i=4;AAAA\x1b\\",
			want: []want{
				{id: 4, cmd: "\x1b_Gf=100,i=4,q=2;AAAA\x1b\\"},
			},
		},
		{
			name: "chunked",
			line: "\x1b_Ga=t,i=3,m=1;AAAA\x1b\\\x1b_Gm=1;BBBB\x1b\\\x1b_Gm=0;CCCC\x1b\\",
			want: []want{
				{id: 3, cmd: "\x1b_Ga=t,i=3,m=1,q=2;AAAA\x1b\\\x1b_Gm=1,q=2;BBBB\x1b\\\x1b_Gm=0,q=2;CCCC\x1b\\"},
			},
		},
		{
			name: "unfinished chunks",
			line: "\x1b_Ga=t,i=3,m=1;AAAA\x1b\\\x1b_Gm=1;BBBB\x1b\\",
			want: nil,
		},
		{
			name: "unterminated",
			line: "\x1b_Ga=t,i=3;AAAA",
			want: nil,
		},
		{
			name: "no image id",
			line: "\x1b_Ga=T,f=100;AAAA\x1b\\",
			want: nil,
		},
		{
			name: "image number",
			line: "\x1b_Ga=T,f=100,i=1,I=5;AAAA\x1b\\",
			want: nil,
		},
		{
			name: "query and delete",
			line: "\x1b_Ga=q,i=31;AAAA\x1b\\\x1b_Ga=d,d=I,i=31\x1b\\",
			want: nil,
		},
		{
			name: "skip chunks of discarded command",
			line: "\x1b_Ga=q,i=31,m=1;AAAA\x1b\\\x1b_Gm=0;BBBB\x1b\\\x1b_Ga=t,i=2;CCCC\x1b\\",
			want: []want{
				{id: 2, cmd: "\x1b_Ga=t,i=2,q=2;CCCC\x1b\\"},
			},
		},
		{
			name: "separate virtual placement",
			line: "\x1b_Ga=t,i=9;AAAA\x1b\\\x1b_Ga=p,U=1,i=9,c=2,r=1\x1b\\",
			want: []want{
				{id: 9, cmd: "\x1b_Ga=t,i=9,q=2;AAAA\x1b\\\x1b_Ga=p,U=1,i=9,c=2,r=1,q=2\x1b\\"},
			},
		},
		{
			name: "two images with text",
			line: "a\x1b_Gi=1;AAAA\x1b\\b\x1b_Gi=2;BBBB\x1b\\c",
			want: []want{
				{id: 1, cmd: "\x1b_Gi=1,q=2;AAAA\x1b\\"},
				{id: 2, cmd: "\x1b_Gi=2,q=2;BBBB\x1b\\"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := parseKittyGraphics([]byte(tt.line))
			if len(got) != len(tt.want) {
				t.Fatalf("parseKittyGraphics() = %d images, want %d", len(got), len(tt.want))
			}
			for i, img := range got {
				if img.id != tt.want[i].id {
					t.Errorf("parseKittyGraphics() id = %v, want %v", img.id, tt.want[i].id)
				}
				if string(img.cmd) != tt.want[i].cmd {
					t.Errorf("parseKittyGraphics() cmd = %q, want %q", img.cmd, tt.want[i].cmd)
				}
			}
		})
	}
}

func Test_kittyImageKey(t *testing.T) {
	tests := []struct {
		name   string
		fg     color.Color
		want   uint32
		wantOk bool
	}{
		{
			name:   "rgb",
			fg:     color.NewHexColor(0xa55089),
			want:   0xa55089,
			wantOk: true,
		},
		{
			name:   "256 colors",
			fg:     color.PaletteColor(42),
			want:   42,
			wantOk: true,
		},
		{
			name:   "default",
			fg:     color.Default,
			want:   0,
			wantOk: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := kittyImageKey(tt.fg)
			if got != tt.want || ok != tt.wantOk {
				t.Errorf("kittyImageKey() = %v, %v, want %v, %v", got, ok, tt.want, tt.wantOk)
			}
		})
	}
}

func Test_store_addImages(t *testing.T) {
	s := NewStore()
	chunk := s.chunks[0]
	s.append(chunk, true, []byte("text\n"))
	if got := s.images.len(); got != 0 {
		t.Fatalf("images = %d, want 0", got)
	}
	// A line without a newline at EOF is joined with the rest later.
	s.append(chunk, true, []byte("\x1b_Ga=T,U=1,i=5,m=1;AAAA\x1b\\"))
	atomic.StoreInt32(&s.noNewlineEOF, 1)
	if got := s.images.len(); got != 0 {
		t.Fatalf("images = %d, want 0", got)
	}
	s.append(chunk, true, []byte("\x1b_Gm=0;BBBB\x1b\\\n"))
	if got := s.images.len(); got != 1 {
		t.Fatalf("images = %d, want 1", got)
	}
	img := s.images.images[5]
	// The same image is kept when the line is read again.
	s.images.add(chunk.lines[len(chunk.lines)-1])
	if s.images.images[5] != img {
		t.Errorf("image is replaced by the same image")
	}
}

func TestRoot_writeKittyImages(t *testing.T) {
	root := rootHelper(t)
	images := &kittyImages{}
	images.add([]byte("\x1b_Ga=T,U=1,i=581259401;AAAA\x1b\\\x1b_Ga=T,U=1,i=5;BBBB\x1b\\"))
	keys := map[uint32]bool{581259401 & kittyKeyMask: true}

	var buf bytes.Buffer
	root.writeKittyImages(&buf, images, keys)
	if got, want := buf.String(), "\x1b_Ga=T,U=1,i=581259401,q=2;AAAA\x1b\\"; got != want {
		t.Errorf("writeKittyImages() = %q, want %q", got, want)
	}
	// Images are sent only once.
	buf.Reset()
	root.writeKittyImages(&buf, images, keys)
	if buf.Len() != 0 {
		t.Errorf("writeKittyImages() = %q, want empty", buf.String())
	}
	// A different image with the same ID is sent again.
	other := &kittyImages{}
	other.add([]byte("\x1b_Ga=T,U=1,i=581259401;CCCC\x1b\\"))
	root.writeKittyImages(&buf, other, keys)
	if got, want := buf.String(), "\x1b_Ga=T,U=1,i=581259401,q=2;CCCC\x1b\\"; got != want {
		t.Errorf("writeKittyImages() = %q, want %q", got, want)
	}
}

func TestRoot_drawKittyGraphics(t *testing.T) {
	tcellNewScreen = fakeScreen
	defer func() {
		tcellNewScreen = tcell.NewScreen
	}()
	const id = 4278190081
	tests := []struct {
		name  string
		topLN int
		rows  []int
	}{
		{
			name:  "whole image",
			topLN: 0,
			rows:  []int{1, 2},
		},
		{
			// The first row that transmits the image and sets the color is not displayed.
			name:  "second row only",
			topLN: 2,
			rows:  []int{0},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root := rootFileReadHelper(t, filepath.Join(testdata, "kitty-graphics.txt"))
			ctx := context.Background()
			root.prepareScreen()
			root.Doc.topLN = tt.topLN
			root.draw(ctx)

			for _, y := range tt.rows {
				str, style, _ := root.Screen.Get(0, y)
				if !strings.HasPrefix(str, kittyPlaceholder) {
					t.Fatalf("Screen.Get(0, %d) = %q, want placeholder", y, str)
				}
				if key, ok := kittyImageKey(style.GetForeground()); !ok || key != id&kittyKeyMask {
					t.Errorf("placeholder key = %v, want %v", key, id&kittyKeyMask)
				}
			}
			if root.kittySent.images[id] == nil {
				t.Errorf("image %d is not sent", id)
			}
			root.deleteKittyImages()
			if len(root.kittySent.images) != 0 {
				t.Errorf("kittySent = %v, want empty", root.kittySent.images)
			}
		})
	}
}
