"""Prepare credentials for one local installation without printing or overwriting them."""
import os
import secrets
from pathlib import Path


def main():
    root = Path(__file__).resolve().parents[1]
    private = root / '.env'
    if private.exists():
        print('Existing .env retained.')
        return
    generated = {'DB_PASSWORD', 'ADMIN_PASSWORD', 'INTERNAL_TOKEN', 'OPENAI_API_KEY', 'ANTHROPIC_API_KEY'}
    lines = []
    for line in (root / '.env.example').read_text(encoding='utf-8').splitlines():
        key, _, _value = line.partition('=')
        lines.append(f'{key}={secrets.token_hex(24)}' if key in generated else line)
    fd = os.open(private, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, 'w', encoding='utf-8') as output:
        output.write('\n'.join(lines) + '\n')
    print('Created .env for the local mock provider and administrator.')


if __name__ == '__main__':
    main()
