"""Fail-closed Linux process restrictions for the SakuraMedia worker."""
import ctypes as c
import errno
import os
from pathlib import Path
import platform
import socket
import sys
import sysconfig

MiB = 1024 * 1024


class IsolationUnavailable(RuntimeError):
    pass


def _check(result):
    if result < 0:
        code = c.get_errno()
        raise OSError(code, os.strerror(code))
    return result


class _PathRule(c.Structure):
    _pack_ = 1  # struct landlock_path_beneath_attr is packed in the Linux UAPI
    _fields_ = [('access', c.c_uint64), ('fd', c.c_int32)]


def _landlock(libc, package, data):
    create, add, restrict = 444, 445, 446  # Linux x86-64 and arm64 UAPI
    if _check(libc.syscall(create, c.c_void_p(), 0, 1)) < 3:
        raise IsolationUnavailable('Landlock ABI 3 required')
    # Filesystem access bits through TRUNCATE (ABI 3). Never allow execution,
    # devices, sockets or FIFOs through the writable data hierarchy.
    handled = c.c_uint64((1 << 15) - 1)
    read_file, read_dir = 1 << 2, 1 << 3
    read_tree = read_file | read_dir
    write_tree = read_tree | sum(1 << bit for bit in (1, 4, 5, 7, 8, 12, 13, 14))
    ruleset = _check(libc.syscall(create, c.byref(handled), c.sizeof(handled), 0))
    try:
        def allow(path, access):
            path = Path(path)
            if path.exists():
                fd = os.open(path, os.O_PATH | os.O_CLOEXEC)
                try:
                    rule = _PathRule(access if path.is_dir() else access & read_file, fd)
                    _check(libc.syscall(add, ruleset, 1, c.byref(rule), 0))
                finally:
                    os.close(fd)

        allow(package, read_tree)
        allow(data, write_tree)
        paths = sysconfig.get_paths()
        for name in ('stdlib', 'platstdlib', 'purelib', 'platlib'):
            allow(paths[name], read_tree)
        for path in ('/lib', '/lib64', '/usr/lib', '/usr/local/lib', '/usr/share/zoneinfo',
                     '/etc/ssl/certs', '/etc/ld.so.cache', '/etc/hosts', '/etc/resolv.conf',
                     '/etc/nsswitch.conf', '/etc/gai.conf', '/etc/localtime', '/dev/urandom'):
            allow(path, read_tree)
        _check(libc.syscall(restrict, ruleset, 0))
    finally:
        os.close(ruleset)


class _Comparison(c.Structure):
    _fields_ = [('arg', c.c_uint), ('op', c.c_int), ('a', c.c_uint64), ('b', c.c_uint64)]


def _seccomp(sec, network):
    sec.seccomp_init.argtypes = [c.c_uint32]
    sec.seccomp_init.restype = c.c_void_p
    sec.seccomp_syscall_resolve_name.argtypes = [c.c_char_p]
    sec.seccomp_rule_add_array.argtypes = [c.c_void_p, c.c_uint32, c.c_int, c.c_uint, c.POINTER(_Comparison)]
    sec.seccomp_load.argtypes = [c.c_void_p]
    sec.seccomp_release.argtypes = [c.c_void_p]
    ctx = sec.seccomp_init(0x7fff0000)  # SCMP_ACT_ALLOW
    if not ctx:
        raise IsolationUnavailable('seccomp initialization failed')
    try:
        def deny(name, *comparisons, error=errno.EPERM):
            number = sec.seccomp_syscall_resolve_name(name.encode('ascii'))
            if number >= 0 and sec.seccomp_rule_add_array(
                ctx, 0x00050000 | error, number, len(comparisons),
                (_Comparison * len(comparisons))(*comparisons) if comparisons else None,
            ) != 0:
                raise IsolationUnavailable('seccomp rule failed')

        forbidden = '''fork vfork clone clone3 execve execveat unshare setns mount umount2
            pivot_root chroot open_by_handle_at name_to_handle_at fsopen fsconfig fsmount
            fspick open_tree move_mount mount_setattr ptrace process_vm_readv process_vm_writev
            process_madvise process_mrelease pidfd_open pidfd_getfd pidfd_send_signal
            kill tkill tgkill rt_sigqueueinfo rt_tgsigqueueinfo kcmp prlimit64
            io_uring_setup io_uring_enter io_uring_register bpf perf_event_open userfaultfd
            keyctl add_key request_key seccomp mknod mknodat msgget msgctl msgsnd
            msgrcv shmget shmat shmdt shmctl semget semop semctl semtimedop
            socketpair bind listen accept accept4 syslog reboot kexec_load kexec_file_load'''
        for syscall in forbidden.split():
            deny(syscall)
        # CPython falls back to fcntl when FIOCLEX is rejected with EACCES.
        # Returning EPERM here breaks tempfile.NamedTemporaryFile after open().
        if network:
            import termios

            # CPython uses FIONBIO to set socket timeouts on Linux.
            deny('ioctl', _Comparison(1, 1, termios.FIONBIO, 0), error=errno.EACCES)  # NE
            # Two comparisons on the same argument are rejected by libseccomp.
            # AF_INET=2, AF_INET6=10; ban all other families using disjoint ranges.
            deny('socket', _Comparison(0, 2, socket.AF_INET, 0))  # LT
            deny('socket', _Comparison(0, 6, socket.AF_INET6, 0))  # GT
            for family in range(socket.AF_INET + 1, socket.AF_INET6):
                deny('socket', _Comparison(0, 4, family, 0))  # EQ
            for kind in range(16):
                if kind not in (socket.SOCK_STREAM, socket.SOCK_DGRAM):
                    deny('socket', _Comparison(1, 7, 15, kind))  # MASKED_EQ
        else:
            deny('ioctl', error=errno.EACCES)
            deny('socket')
        if sec.seccomp_load(ctx) != 0:
            raise IsolationUnavailable('seccomp filter installation failed')
    finally:
        sec.seccomp_release(ctx)


def isolate(package, data, network):
    if sys.platform != 'linux' or platform.machine() not in ('x86_64', 'aarch64'):
        raise IsolationUnavailable('Linux x86-64/arm64 required')
    import resource

    libc = c.CDLL(None, use_errno=True)
    try:
        sec = c.CDLL('libseccomp.so.2')
        _check(libc.prctl(38, 1, 0, 0, 0))  # PR_SET_NO_NEW_PRIVS
        _check(libc.prctl(4, 0, 0, 0, 0))   # PR_SET_DUMPABLE
        # Remove every current capability, including inside a root Docker image.
        header = (c.c_uint32 * 2)(0x20080522, 0)
        caps = (c.c_uint32 * 6)()
        _check(libc.capset(c.byref(header), c.byref(caps)))
        for kind, limit in ((resource.RLIMIT_CORE, 0), (resource.RLIMIT_AS, 384 * MiB),
                            (resource.RLIMIT_FSIZE, 24 * MiB), (resource.RLIMIT_NOFILE, 64)):
            _, hard = resource.getrlimit(kind)
            limit = min(hard, limit) if hard >= 0 else limit
            resource.setrlimit(kind, (limit, limit))
        _landlock(libc, package, data)
        _seccomp(sec, network)
    except OSError as exc:
        raise IsolationUnavailable('Linux worker isolation unavailable') from exc
