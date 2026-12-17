package fnosdb

import "strings"

// posixNormpath mirrors posixpath.normpath: collapses redundant separators and
// resolves "." / ".." segments lexically, keeping a leading "//" only for
// exactly two leading slashes.
func posixNormpath(path string) string {
	if path == "" {
		return "."
	}
	initial := ""
	if strings.HasPrefix(path, "/") {
		if strings.HasPrefix(path, "//") && !strings.HasPrefix(path, "///") {
			initial = "//"
		} else {
			initial = "/"
		}
	}
	parts := strings.Split(path, "/")
	out := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part {
		case "", ".":
			continue
		case "..":
			if len(out) > 0 && out[len(out)-1] != ".." {
				out = out[:len(out)-1]
				continue
			}
			if initial != "" {
				continue
			}
			out = append(out, "..")
		default:
			out = append(out, part)
		}
	}
	joined := strings.Join(out, "/")
	if initial == "" {
		if joined == "" {
			return "."
		}
		return joined
	}
	return initial + joined
}

// posixDirname mirrors posixpath.dirname.
func posixDirname(path string) string {
	head, _ := posixSplit(path)
	return head
}

// posixSplit mirrors posixpath.split.
func posixSplit(path string) (string, string) {
	index := strings.LastIndex(path, "/") + 1
	head := path[:index]
	tail := path[index:]
	head = strings.TrimRight(head, "/")
	if head != "" && strings.Trim(head, "/") == "" {
		head = "/"
	}
	return head, tail
}

// posixExt mirrors posixpath.splitext: the extension of a filename begins at
// the last dot that is not the first character.
func posixExt(path string) string {
	_, name := posixSplit(path)
	index := strings.LastIndex(name, ".")
	if index > 0 && strings.Trim(name[:index], ".") != "" {
		return name[index:]
	}
	return ""
}
