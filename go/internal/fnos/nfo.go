package fnos

import (
	"encoding/xml"
	"fmt"
	"os"
	"strconv"
	"strings"
)

// Actor is one NFO <actor> entry.
type Actor struct {
	Name  string
	Thumb string
}

// Meta is the parsed NFO metadata (fnos_bridge/nfo.py parse()).
type Meta struct {
	Title         string
	OriginalTitle string
	Num           string
	Plot          string
	Runtime       int
	Premiered     string
	Studio        string
	MPAA          string
	Genres        []string
	Actors        []Actor
	IsAdult       bool
	NFOPath       string
}

type xmlUniqueID struct {
	Type string `xml:"type,attr"`
	Text string `xml:",chardata"`
}

type xmlActor struct {
	Name  string `xml:"name"`
	Thumb string `xml:"thumb"`
}

type xmlMovie struct {
	XMLName   xml.Name
	Title     string        `xml:"title"`
	Original  string        `xml:"originaltitle"`
	Plot      string        `xml:"plot"`
	Outline   string        `xml:"outline"`
	Runtime   string        `xml:"runtime"`
	Premiered string        `xml:"premiered"`
	Released  string        `xml:"releasedate"`
	Year      string        `xml:"year"`
	Studio    string        `xml:"studio"`
	MPAA      string        `xml:"mpaa"`
	Genres    []string      `xml:"genre"`
	Tags      []string      `xml:"tag"`
	Actors    []xmlActor    `xml:"actor"`
	UniqueIDs []xmlUniqueID `xml:"uniqueid"`
	Num       string        `xml:"num"`
	Movie     *xmlMovie     `xml:"movie"`
}

func cleanText(value string) string {
	return strings.TrimSpace(value)
}

func parseXMLInt(value string) int {
	text := strings.TrimSpace(value)
	if text == "" {
		return 0
	}
	if n, err := strconv.Atoi(text); err == nil {
		return n
	}
	if f, err := strconv.ParseFloat(text, 64); err == nil {
		return int(f)
	}
	return 0
}

// ParseNFO parses one Kodi/Emby NFO file. A malformed XML document returns an
// error (Python's parse returns None and the runner reports "NFO 解析失败").
func ParseNFO(path string) (*Meta, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseNFOBytes(data)
}

// ParseNFOBytes parses NFO XML from memory.
func ParseNFOBytes(data []byte) (*Meta, error) {
	var root xmlMovie
	decoder := xml.NewDecoder(strings.NewReader(string(data)))
	// ElementTree is lenient about leading whitespace/declarations; Go's
	// decoder handles the XML declaration but chokes on leading BOMs.
	if err := decoder.Decode(&root); err != nil {
		return nil, fmt.Errorf("NFO 解析失败: %w", err)
	}
	node := &root
	if root.Movie != nil {
		node = root.Movie
	}
	title := cleanText(node.Title)
	originalTitle := cleanText(node.Original)
	if originalTitle == "" {
		originalTitle = title
	}
	plot := cleanText(node.Plot)
	if plot == "" {
		plot = cleanText(node.Outline)
	}
	premiered := cleanText(node.Premiered)
	if premiered == "" {
		premiered = cleanText(node.Released)
	}
	year := cleanText(node.Year)
	genres := make([]string, 0, len(node.Genres)+len(node.Tags))
	seen := map[string]bool{}
	for _, tag := range append(append([]string{}, node.Genres...), node.Tags...) {
		text := cleanText(tag)
		if text == "" || seen[text] {
			continue
		}
		seen[text] = true
		genres = append(genres, text)
	}
	actors := make([]Actor, 0, len(node.Actors))
	for _, actor := range node.Actors {
		name := cleanText(actor.Name)
		if name == "" {
			continue
		}
		actors = append(actors, Actor{Name: name, Thumb: cleanText(actor.Thumb)})
	}
	num := ""
	for _, unique := range node.UniqueIDs {
		kind := strings.ToLower(strings.TrimSpace(unique.Type))
		if kind == "num" || kind == "cid" {
			if text := cleanText(unique.Text); text != "" {
				num = text
				break
			}
		}
	}
	if num == "" {
		num = cleanText(node.Num)
	}
	if premiered == "" && year != "" {
		premiered = year + "-01-01"
	}
	isAdult := num != ""
	if !isAdult {
		for _, genre := range genres {
			if genre == "无码" || genre == "有码" || genre == "無修正" {
				isAdult = true
				break
			}
		}
	}
	return &Meta{
		Title:         title,
		OriginalTitle: originalTitle,
		Num:           num,
		Plot:          plot,
		Runtime:       parseXMLInt(cleanText(node.Runtime)),
		Premiered:     premiered,
		Studio:        cleanText(node.Studio),
		MPAA:          cleanText(node.MPAA),
		Genres:        genres,
		Actors:        actors,
		IsAdult:       isAdult,
	}, nil
}
