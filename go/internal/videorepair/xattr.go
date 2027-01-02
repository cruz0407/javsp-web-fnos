package videorepair

import (
	"bytes"
	"strings"
)

const (
	accessACL     = "system.posix_acl_access"
	defaultACL    = "system.posix_acl_default"
	trimACL       = "system.trim_acl"
	maxXattrBytes = 64 << 10 // aggregate value budget, separate from Linux's 64 KiB list limit
	maxXattrCount = 256
)

// Refuse privilege grants, integrity bindings, LSM labels and filesystem
// control metadata even if the container is privileged enough to write them.
// Other vendor metadata must pass both a real write and exact fd readback.
func unsafeXattr(name string) bool {
	switch name {
	case defaultACL, "security.capability", "security.ima", "security.evm", "security.selinux", "security.apparmor", "security.tomoyo", "system.data":
		return true
	}
	for _, prefix := range []string{"security.SMACK", "trusted.overlay.", "user.overlay.", "trusted.afr.", "trusted.glusterfs.", "trusted.gfid", "trusted.fscrypt.", "system.fscrypt.", "system.fsverity."} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

// Apply POSIX permissions before vendor ACLs because a POSIX mask update can
// alter mode bits. Apply the SMB descriptor last. Never expose syscall details.
func restoreSystemAttrs(attrs map[string][]byte, set func(string, []byte) error, clearInherited func() error) error {
	write := func(k string) error {
		if v, ok := attrs[k]; ok && set(k, v) != nil {
			return failf(CodeConflict, "无法写入文件扩展属性或 ACL，原文件未替换")
		}
		return nil
	}
	if err := write(accessACL); err != nil {
		return err
	}
	for k := range attrs {
		if strings.HasPrefix(k, "user.") || k == accessACL || k == trimACL || k == "security.NTACL" {
			continue
		}
		if err := write(k); err != nil {
			return err
		}
	}
	if _, ok := attrs[trimACL]; !ok && clearInherited() != nil {
		return failf(CodeConflict, "无法清除候选继承的文件 ACL，原文件未替换")
	}
	if err := write(trimACL); err != nil {
		return err
	}
	return write("security.NTACL")
}

// Clear attributes inherited by a private staging inode (candidate.part or
// restore.part) when the source snapshot does not carry them. accessACL and
// trimACL stay with their dedicated clear/restore flow; attributes present in
// want are left for the caller to overwrite with the source value. The locked
// source inode is never passed here. Protected names remain rejected even
// though the candidate snapshot already checked them.
func clearInheritedAttrs(existing, want map[string][]byte, remove func(string) error) error {
	for k := range existing {
		if k == accessACL || k == trimACL {
			continue
		}
		if unsafeXattr(k) {
			return failf(CodeConflict, "源或候选包含无法安全移植的受保护属性")
		}
		if _, ok := want[k]; ok {
			continue
		}
		if remove(k) != nil {
			return failf(CodeConflict, "无法清除待替换文件继承的扩展属性，原文件未替换")
		}
	}
	return nil
}

// snapshotXattrs only handles regular files.
func snapshotXattrs(list []byte, get func(string, []byte) (int, error)) (map[string][]byte, error) {
	attrs := make(map[string][]byte)
	remaining := maxXattrBytes
	for len(list) > 0 {
		raw, rest, ok := bytes.Cut(list, []byte{0})
		list = rest
		name := string(raw)
		_, duplicate := attrs[name]
		namespace, suffix, qualified := strings.Cut(name, ".")
		if !ok || duplicate || namespace == "" || (qualified && suffix == "") || len(name) > 255 || len(attrs) >= maxXattrCount {
			return nil, failf(CodeConflict, "扩展属性列表格式异常或超过数量限制")
		}
		if unsafeXattr(name) {
			return nil, failf(CodeConflict, "源或候选包含无法安全移植的受保护属性")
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
