package artwork

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// nfoNode is a minimal order-preserving XML element tree used to rewrite the
// handful of tags the metadata/copy editors own while keeping every other NFO
// field untouched (nfo_copy.py / tasks._write_metadata_nfo).
type nfoNode struct {
	Name     xml.Name
	Attr     []xml.Attr
	Children []*nfoNode
	Text     string
}

type nfoParseState int

const (
	nfoParsed nfoParseState = iota
	nfoMissing
	nfoInvalid
)

func emptyMovieNode() *nfoNode {
	return &nfoNode{Name: xml.Name{Local: "movie"}}
}

func parseNFOTreeState(path string) (*nfoNode, nfoParseState) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return emptyMovieNode(), nfoMissing
		}
		return emptyMovieNode(), nfoInvalid
	}
	dec := xml.NewDecoder(bytes.NewReader(data))
	var root *nfoNode
	var stack []*nfoNode
	for {
		token, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return emptyMovieNode(), nfoInvalid
		}
		switch t := token.(type) {
		case xml.StartElement:
			node := &nfoNode{Name: t.Name, Attr: append([]xml.Attr(nil), t.Attr...)}
			if len(stack) == 0 {
				root = node
			} else {
				parent := stack[len(stack)-1]
				parent.Children = append(parent.Children, node)
			}
			stack = append(stack, node)
		case xml.EndElement:
			if len(stack) > 0 {
				stack = stack[:len(stack)-1]
			}
		case xml.CharData:
			if len(stack) > 0 {
				current := stack[len(stack)-1]
				if len(current.Children) == 0 {
					current.Text += string(t)
				}
			}
		}
	}
	if root == nil || root.Name.Local != "movie" || len(stack) != 0 {
		return emptyMovieNode(), nfoInvalid
	}
	return root, nfoParsed
}

func parseNFOTree(path string) (*nfoNode, bool) {
	root, state := parseNFOTreeState(path)
	return root, state == nfoParsed
}

func (n *nfoNode) childTags(tag string) []*nfoNode {
	var out []*nfoNode
	for _, child := range n.Children {
		if child.Name.Local == tag {
			out = append(out, child)
		}
	}
	return out
}

func (n *nfoNode) removeChildren(tag string) {
	kept := n.Children[:0]
	for _, child := range n.Children {
		if child.Name.Local == tag {
			continue
		}
		kept = append(kept, child)
	}
	n.Children = kept
}

func (n *nfoNode) replaceText(tag, value string) {
	matches := n.childTags(tag)
	if value != "" {
		var target *nfoNode
		if len(matches) > 0 {
			target = matches[0]
		} else {
			target = &nfoNode{Name: xml.Name{Local: tag}}
			n.Children = append(n.Children, target)
		}
		target.Text = value
		target.Children = nil
		if len(matches) > 1 {
			remove := map[*nfoNode]bool{}
			for _, extra := range matches[1:] {
				remove[extra] = true
			}
			kept := n.Children[:0]
			for _, child := range n.Children {
				if remove[child] {
					continue
				}
				kept = append(kept, child)
			}
			n.Children = kept
		}
		return
	}
	n.removeChildren(tag)
}

func (n *nfoNode) addChild(tag, text string, attrs ...xml.Attr) *nfoNode {
	child := &nfoNode{Name: xml.Name{Local: tag}, Attr: attrs, Text: text}
	n.Children = append(n.Children, child)
	return child
}

func escapeXMLText(text string) string {
	var buf bytes.Buffer
	_ = xml.EscapeText(&buf, []byte(text))
	return buf.String()
}

func writeNFONode(b *strings.Builder, node *nfoNode, depth int) {
	indent := strings.Repeat("  ", depth)
	b.WriteString(indent)
	b.WriteByte('<')
	b.WriteString(node.Name.Local)
	for _, attr := range node.Attr {
		b.WriteByte(' ')
		b.WriteString(attr.Name.Local)
		b.WriteString(`="`)
		b.WriteString(escapeXMLText(attr.Value))
		b.WriteByte('"')
	}
	if len(node.Children) == 0 {
		if node.Text == "" {
			if len(node.Attr) == 0 {
				b.WriteString(" />")
				return
			}
			b.WriteString("></")
			b.WriteString(node.Name.Local)
			b.WriteByte('>')
			return
		}
		b.WriteByte('>')
		b.WriteString(escapeXMLText(node.Text))
		b.WriteString("</")
		b.WriteString(node.Name.Local)
		b.WriteByte('>')
		return
	}
	b.WriteString(">\n")
	for _, child := range node.Children {
		writeNFONode(b, child, depth+1)
		b.WriteByte('\n')
	}
	b.WriteString(indent)
	b.WriteString("</")
	b.WriteString(node.Name.Local)
	b.WriteByte('>')
}

func serializeNFO(root *nfoNode) string {
	var b strings.Builder
	b.WriteString("<?xml version='1.0' encoding='utf-8'?>\n")
	writeNFONode(&b, root, 0)
	b.WriteByte('\n')
	return b.String()
}

func writeNFOTree(path string, root *nfoNode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	temporary := path + ".tmp"
	if err := os.WriteFile(temporary, []byte(serializeNFO(root)), 0o644); err != nil {
		return err
	}
	return os.Rename(temporary, path)
}

func hasAttr(node *nfoNode, name, value string) bool {
	for _, attr := range node.Attr {
		if attr.Name.Local == name && attr.Value == value {
			return true
		}
	}
	return false
}

// writeMetadataNFO mirrors tasks._write_metadata_nfo. Keys absent from the
// merged metadata are left untouched so a partial edit cannot erase fields
// such as the existing actor list or uniqueid.
func writeMetadataNFO(task map[string]any, metadata map[string]any) (string, error) {
	path, ok := selectTaskNFOPath(task)
	if !ok {
		return "", fmt.Errorf("目录中存在多个 NFO，无法确定与当前影片绑定的文件")
	}
	dvdidForCheck := ""
	if strings.TrimSpace(stringOf(metadata["dvdid"])) == "" {
		dvdidForCheck = stringOf(task["dvdid"])
	}
	if problem := validateTaskNFOTarget(task, path, dvdidForCheck); problem != "" {
		return "", fmt.Errorf("%s", problem)
	}
	root, state := parseNFOTreeState(path)
	if state == nfoInvalid {
		return "", fmt.Errorf("NFO 已存在但无法读取或解析，已保留原文件")
	}
	if state == nfoMissing {
		root = emptyMovieNode()
	}
	for _, pair := range [][2]string{
		{"title", "title"}, {"plot", "plot"}, {"director", "director"},
		{"studio", "producer"}, {"publisher", "publisher"}, {"premiered", "publish_date"},
	} {
		if _, ok := metadata[pair[1]]; ok {
			root.replaceText(pair[0], stringOf(metadata[pair[1]]))
		}
	}
	if _, ok := metadata["dvdid"]; ok {
		kept := root.Children[:0]
		for _, child := range root.Children {
			if child.Name.Local == "uniqueid" && hasAttr(child, "type", "num") {
				continue
			}
			kept = append(kept, child)
		}
		root.Children = kept
		dvdid := stringOf(metadata["dvdid"])
		if dvdid != "" {
			root.addChild("uniqueid", dvdid, xml.Attr{Name: xml.Name{Local: "type"}, Value: "num"}, xml.Attr{Name: xml.Name{Local: "default"}, Value: "true"})
		}
	}
	if _, ok := metadata["actress"]; ok {
		root.removeChildren("actor")
		for _, raw := range asList(metadata["actress"]) {
			name := strings.TrimSpace(stringOf(raw))
			if name == "" {
				continue
			}
			actor := root.addChild("actor", "")
			actor.addChild("name", name)
		}
	}
	if err := writeNFOTree(path, root); err != nil {
		return "", err
	}
	return path, nil
}

// writeActorsNFO rewrites only the <actor> tags of an existing NFO (#215 actor
// backfill). Every other tag (title, plot, uniqueid, set, tag, ...) keeps its
// value and order. A missing/unparsable NFO is refused instead of creating a
// new one from scratch.
func writeActorsNFO(path string, actors []any) error {
	root, valid := parseNFOTree(path)
	if !valid {
		return fmt.Errorf("NFO 无法读取或不是 movie 资料")
	}
	names := make([]string, 0, len(actors))
	for _, raw := range actors {
		name := strings.TrimSpace(stringOf(raw))
		if name != "" {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return fmt.Errorf("没有可写入的演员")
	}
	root.removeChildren("actor")
	for _, name := range names {
		actor := root.addChild("actor", "")
		actor.addChild("name", name)
	}
	return writeNFOTree(path, root)
}

// writeCopyNFO mirrors nfo_copy.write_copy_nfo: missing targets are created,
// while an existing unreadable/invalid NFO is preserved and reported.
func writeCopyNFO(path string, values map[string]string, dvdid string) error {
	root, state := parseNFOTreeState(path)
	if state == nfoInvalid {
		return fmt.Errorf("NFO 已存在但无法读取或解析，已保留原文件")
	}
	if state == nfoMissing {
		root = emptyMovieNode()
		if dvdid != "" {
			root.addChild("uniqueid", dvdid, xml.Attr{Name: xml.Name{Local: "type"}, Value: "num"}, xml.Attr{Name: xml.Name{Local: "default"}, Value: "true"})
		}
	}
	for _, tag := range []string{"plot", "originalplot"} {
		if value, ok := values[tag]; ok {
			root.replaceText(tag, value)
		}
	}
	return writeNFOTree(path, root)
}

func formatNFOError(err error) string {
	if err == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(err))
}
