"""Initialize Relay or extend an existing installation with a broker credential."""
import os
import secrets
from pathlib import Path


def main():
    root = Path(__file__).resolve().parents[1]
    template = (root / '.env.example').read_text(encoding='utf-8').splitlines()
    private = root / '.env'
    generated = {'DB_PASSWORD', 'ADMIN_PASSWORD', 'RABBITMQ_PASSWORD', 'INTERNAL_TOKEN',
                 'OPENAI_API_KEY', 'ANTHROPIC_API_KEY'}
    with os.fdopen(os.open(private, os.O_RDWR | os.O_CREAT, 0o600), 'r+b') as output:
        if os.name == 'nt':
            import msvcrt
            msvcrt.locking(output.fileno(), msvcrt.LK_LOCK, 1)
        else:
            import fcntl
            fcntl.flock(output, fcntl.LOCK_EX)
        content = output.read()
        if not content:
            lines = []
            for line in template:
                key = line.partition('=')[0]
                lines.append(f'{key}={secrets.token_hex(24)}' if key in generated else line)
            output.write(('\n'.join(lines) + '\n').encode('utf-8'))
            print('Initialized Relay credentials.')
            return
        # Upgrade without serializing or replacing any user-provided settings.
        for line in content.splitlines():
            name, sep, value = line.strip().removeprefix(b'export ').partition(b'=')
            if sep and name.strip() == b'RABBITMQ_PASSWORD':
                if value.strip() in (b'', b"''", b'""'):
                    raise SystemExit('Set the existing empty RABBITMQ_PASSWORD in .env.')
                print('Existing .env retained.')
                return
        if not content.endswith(b'\n'):
            output.write(b'\n')
        output.write(f'RABBITMQ_PASSWORD={secrets.token_hex(24)}\n'.encode('ascii'))
        print('Added the broker credential to the existing .env.')


if __name__ == '__main__':
    main()
