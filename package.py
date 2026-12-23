"""全部の OS 向けに組み立て、dist/ にパッケージを作る。macOS の上で動かす。"""
import gzip, hashlib, io, os, shutil, subprocess, sys, tarfile, tempfile, zipfile
from concurrent.futures import ThreadPoolExecutor
from pathlib import Path

VERSION = sys.argv[1] if len(sys.argv) > 1 else sys.exit('使い方: python3 package.py 0.2.0')
ROOT = Path(__file__).parent
DIST = ROOT / 'dist'
README = (ROOT / 'README.md').read_text().replace('![円卓の画面](docs/screen.png)\n\n', '').encode()


def build(tmp, goos, arch):
    out = tmp / f'{goos}-{arch}' / ('entaku.exe' if goos == 'windows' else 'entaku')
    subprocess.run(['go', 'build', '-trimpath', '-buildvcs=false', '-ldflags', f'-s -w -X main.version={VERSION}', '-o', out, '.'],
                   cwd=ROOT, check=True, env={**os.environ, 'GOOS': goos, 'GOARCH': arch, 'CGO_ENABLED': '0'})
    return out


def tar_gz(files):
    raw = io.BytesIO()
    with tarfile.open(fileobj=raw, mode='w', format=tarfile.GNU_FORMAT) as t:
        for name, data, mode in files:
            info = tarfile.TarInfo(name)
            info.mode, info.uname, info.gname = mode, 'root', 'root'
            if data is None:
                info.type = tarfile.DIRTYPE
                t.addfile(info)
            else:
                info.size = len(data)
                t.addfile(info, io.BytesIO(data))
    return gzip.compress(raw.getvalue(), mtime=0)


def deb(binary, arch):
    size = (len(binary) + len(README)) // 1024 + 1
    control = f'''Package: entaku
Version: {VERSION}
Architecture: {arch}
Maintainer: OTA-EITA <OTA-EITA@users.noreply.github.com>
Installed-Size: {size}
Section: utils
Priority: optional
Homepage: https://github.com/OTA-EITA/entaku
Description: AI agents answer and discuss one question at a round table
'''.encode()
    dirs = ['./', './usr/', './usr/bin/', './usr/share/', './usr/share/doc/', './usr/share/doc/entaku/']
    data = tar_gz([(d, None, 0o755) for d in dirs] + [('./usr/bin/entaku', binary, 0o755), ('./usr/share/doc/entaku/README.md', README, 0o644)])
    out = b'!<arch>\n'
    for name, body in [('debian-binary', b'2.0\n'), ('control.tar.gz', tar_gz([('./', None, 0o755), ('./control', control, 0o644)])), ('data.tar.gz', data)]:
        out += f'{name:<16}{0:<12}{0:<6}{0:<6}{"100644":<8}{len(body):<10}`\n'.encode() + body + b'\n' * (len(body) % 2)
    return out


def main():
    shutil.rmtree(DIST, ignore_errors=True)
    DIST.mkdir()
    with tempfile.TemporaryDirectory() as t:
        tmp = Path(t)
        targets = [(o, a) for o in ('windows', 'linux', 'darwin') for a in ('amd64', 'arm64')]
        with ThreadPoolExecutor(3) as pool:
            built = dict(zip(targets, pool.map(lambda x: build(tmp, *x), targets)))
        for arch in ('amd64', 'arm64'):
            with zipfile.ZipFile(DIST / f'entaku-{VERSION}-windows-{arch}.zip', 'w', zipfile.ZIP_DEFLATED) as z:
                z.write(built['windows', arch], 'entaku/entaku.exe')
                z.writestr('entaku/README.md', README)
            binary = built['linux', arch].read_bytes()
            (DIST / f'entaku-{VERSION}-linux-{arch}.tar.gz').write_bytes(tar_gz([('entaku/', None, 0o755), ('entaku/entaku', binary, 0o755), ('entaku/README.md', README, 0o644)]))
            (DIST / f'entaku_{VERSION}_{arch}.deb').write_bytes(deb(binary, arch))
        # macOS は Intel と Apple シリコンを1つにまとめる
        app = tmp / 'mac' / 'usr' / 'local' / 'bin' / 'entaku'
        app.parent.mkdir(parents=True)
        subprocess.run(['lipo', '-create', built['darwin', 'amd64'], built['darwin', 'arm64'], '-output', app], check=True)
        app.chmod(0o755)
        subprocess.run(['pkgbuild', '--quiet', '--root', tmp / 'mac', '--identifier', 'com.github.ota-eita.entaku', '--version', VERSION,
                        '--install-location', '/', DIST / f'entaku-{VERSION}-macos.pkg'], check=True)
    files = sorted(DIST.iterdir())
    (DIST / 'SHA256SUMS').write_text(''.join(f'{hashlib.sha256(f.read_bytes()).hexdigest()}  {f.name}\n' for f in files))
    for f in files:
        print(f'{f.stat().st_size / 1e6:5.1f} MB  {f.name}')


main()
