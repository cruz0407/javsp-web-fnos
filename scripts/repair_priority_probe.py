"""Run the real Linux helper against ffmpeg -version, never against media."""
import json
import os
import subprocess
from pathlib import Path


def main() -> None:
    for line in Path('/proc/self/status').read_text().splitlines():
        if line.startswith(('Seccomp:', 'CapEff:')):
            print(line)
    read_fd, write_fd = os.pipe()
    with os.fdopen(read_fd, 'rb') as reader:
        with os.fdopen(write_fd, 'wb'):
            config = {'tool_path': '/usr/bin/ffmpeg', 'args': ['-version'],
                      'low_priority': True, 'priority': 'low', 'handshake_fd': write_fd}
            subprocess.run(['/app/javsp-go', '--javsp-repair-launch-helper'],
                           input=json.dumps(config).encode(), pass_fds=(write_fd,),
                           stdout=subprocess.DEVNULL, check=True, timeout=10)
        try:
            hs = json.load(reader)
        except ValueError as exc:
            raise SystemExit('invalid repair helper handshake') from exc
    print('repair helper:', hs)
    if (hs.get('nice_state') != 'applied' or hs.get('nice') != 19
            or hs.get('ioprio_state') != 'applied' or hs.get('ioprio') != 3 << 13):
        raise SystemExit('unexpected scheduling readback; inspect helper errno above')


if __name__ == '__main__':
    main()
