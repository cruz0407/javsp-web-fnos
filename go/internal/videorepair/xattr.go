package videorepair

import (
	"bytes"
	"strings"
)

const (
	accessACL     = "system.posix_acl_access"
	maxXattrBytes = 64 << 10 // aggregate value budget, separate from Linux's 64 KiB list limit
	maxXattrCount = 256
)

// Only for regular files. Default ACLs belong to directories; capabilities,
// integrity signatures, labels and unknown privileged namespaces are not portable.
func snapshotXattrs(list []byte, get func(string, []byte) (int, error)) (map[string][]byte, error) {
	attrs := make(map[string][]byte)
	remaining := maxXattrBytes
	for len(list) > 0 {
		raw, rest, ok := bytes.Cut(list, []byte{0})
		list = rest
		name := string(raw)
		_, duplicate := attrs[name]
		if !ok || duplicate || len(name) > 255 || len(attrs) >= maxXattrCount || !(name == accessACL || name == "security.NTACL" || (strings.HasPrefix(name, "user.") && len(name) > 5)) {
			return nil, failf(CodeConflict, "扩展属性/ACL 类型不支持或列表异常，无法安全保留")
		}
		size, err := get(name, nil)
		if err != nil || size < 0 || size > remaining {
			return nil, failf(CodeConflict, "无法读取扩展属性/ACL 或总大小超限")
		}
		value := make([]byte, max(size, 1)) // non-zero buffer even when checking an empty value
		if n, err := get(name, value); err != nil || n != size {
			return nil, failf(CodeConflict, "扩展属性/ACL 读取失败或已变化")
		}
		attrs[name] = value[:size]
		remaining -= size
	}
	return attrs, nil
}
