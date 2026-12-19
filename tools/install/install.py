#!/usr/bin/env python3
"""Prepare and inspect one isolated Linux Docker installation.

The product is two images: the core (which also runs build, render and media
jobs in-process) and an optional update sidecar. This installer therefore only
creates directories, a ``resources.yaml`` tier, an empty target list, a keyring,
the compose file and the ``.env`` the sidecar rewrites. It never starts, stops
or restarts anything unless asked, and it never refuses a small host: memory and
swap problems are printed as ``[WARN]`` and the exit status stays 0.
"""
import argparse
import base64
import hashlib
import json
import math
import os
from pathlib import Path
import re
import secrets
import shutil
import subprocess
import sys
from urllib.parse import urlsplit

FORMAT = 1
PROFILES = ('compact', 'standard', 'balanced', 'throughput')
PRESETS = {
    'compact': {'hostGiB': 2, 'memory': '768MiB', 'cpu': 1, 'go': '160MiB', 'requests': 64, 'readers': 2, 'nodeMb': 384},
    'standard': {'hostGiB': 4, 'memory': '1024MiB', 'cpu': 2, 'go': '256MiB', 'requests': 128, 'readers': 4, 'nodeMb': 512},
    'balanced': {'hostGiB': 8, 'memory': '1536MiB', 'cpu': 2, 'go': '384MiB', 'requests': 256, 'readers': 8, 'nodeMb': 768},
    'throughput': {'hostGiB': 16, 'memory': '2048MiB', 'cpu': 4, 'go': '512MiB', 'requests': 512, 'readers': 12, 'nodeMb': 1024},
}
ROLES = ('core', 'updater')
DEFAULT_REGISTRY = 'docker.cnb.cool/sorkai/sedgeblog'


class InstallError(Exception):
    pass


def encoded(value):
    return (json.dumps(value, ensure_ascii=False, indent=2) + '\n').encode()


def atomic(path, data, *, owner=False):
    if path.is_symlink():
        raise InstallError(f'拒绝符号链接：{path}')
    temp = path.with_name('.' + path.name + '.' + secrets.token_hex(6))
    try:
        with temp.open('xb') as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        temp.chmod(0o600)
        if owner and os.geteuid() == 0:
            os.chown(temp, 1000, 1000)
        os.replace(temp, path)
        descriptor = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(descriptor)
        finally:
            os.close(descriptor)
    finally:
        temp.unlink(missing_ok=True)


def own(path):
    """Hand a prepared path to the container user when the installer runs as root."""
    if os.geteuid() == 0:
        os.chown(path, 1000, 1000)


def once(path, data, *, owner=False):
    if path.exists() or path.is_symlink():
        if path.is_symlink() or not path.is_file() or path.read_bytes() != data:
            raise InstallError(f'现有文件与安装配置不同，已保留：{path}')
    else:
        atomic(path, data, owner=owner)


def safe_root(value):
    path = Path(value)
    if not path.is_absolute() or not re.fullmatch(r'/[A-Za-z0-9_./-]+', value):
        raise InstallError('安装目录须为不含空格的绝对路径，仅可含英文、数字、点、短横线和下划线')
    if '..' in path.parts or len(path.parts) < 3 or path.resolve() != path:
        raise InstallError('安装目录不能是根目录、一级目录或经过符号链接')
    return path


def checked_origin(value):
    match = re.fullmatch(r'(https?)://([A-Za-z0-9.-]+|\[::1\])(?::([0-9]{1,5}))?', value or '')
    if not match:
        raise InstallError('管理来源必须是 http(s)://host[:port]，不带路径、凭据或查询')
    scheme, host, port = match.group(1), match.group(2), match.group(3)
    if scheme == 'http' and host not in ('localhost', '127.0.0.1', '[::1]'):
        raise InstallError('公网管理来源必须使用 HTTPS')
    if port is not None and not (1 <= int(port) <= 65535):
        raise InstallError('端口超出范围')
    return value


def host_swap_bytes():
    try:
        for line in Path('/proc/meminfo').read_text().splitlines():
            fields = line.split()
            if len(fields) == 3 and fields[0] == 'SwapTotal:':
                return int(fields[1]) * 1024
    except OSError:
        return 0
    return 0


def host_memory_bytes():
    try:
        for line in Path('/proc/meminfo').read_text().splitlines():
            fields = line.split()
            if len(fields) == 3 and fields[0] == 'MemTotal:':
                return int(fields[1]) * 1024
    except OSError:
        return 0
    return 0


def warnings_for(profile, memory, swap):
    """Return advisory messages. Never raises: a small host is not an error."""
    messages = []
    preset = PRESETS[profile]
    suggested = preset['hostGiB'] * 1024 ** 3
    if memory and memory < suggested:
        messages.append(
            f'主机可用内存 {memory // (1024 ** 2)} MiB 低于 {profile} 档建议的 '
            f'{preset["hostGiB"]} GiB；可以继续安装，但建议开启 swap 或改用更低档位'
        )
    if swap == 0 and memory and memory <= 4 * 1024 ** 3:
        messages.append('主机未检测到 swap；2–4 GiB 主机建议至少开启 1 GiB swap 以缓冲构建峰值')
    return messages


def resource_document(profile):
    preset = PRESETS[profile]
    return f'''schemaVersion: 1
profile: {profile}

core:
  memory: {preset["memory"]}
  cpu: {preset["cpu"]}
  goMemoryTarget: {preset["go"]}
  maxRequests: {preset["requests"]}
  requestTimeout: 120s
  readHeaderTimeout: 10s

database:
  readConnections: {preset["readers"]}
  cachePerConnection: 4MiB
  busyTimeout: 5s

updater:
  memory: 192MiB
  cpu: 0.25
'''


def image_repo(reference):
    no_digest = reference.split('@', 1)[0]
    last_slash = no_digest.rfind('/')
    last_colon = no_digest.rfind(':')
    return no_digest[:last_colon] if last_colon > last_slash else no_digest


def memory_m(value):
    match = re.fullmatch(r'\s*([0-9]+)\s*([MmGg])[Ii]?[Bb]?\s*', str(value))
    if not match:
        raise InstallError(f'无法解析内存限制：{value}')
    num = int(match.group(1))
    if match.group(2).lower() == 'g':
        num *= 1024
    return f'{num}m'


def ceil_cpu(value):
    return max(1, math.ceil(float(value)))


def preserve_live_file(path, default_data, *, owner=False):
    if path.is_symlink():
        raise InstallError(f'拒绝符号链接：{path}')
    if path.exists():
        if not path.is_file():
            raise InstallError(f'现有路径不是普通文件，已保留：{path}')
        return
    atomic(path, default_data, owner=owner)


def compose_text(origin, port):
    return f'''name: sedgeblog-go
services:
  core:
    image: ${{SEDGE_CORE_IMAGE:?set the core image reference}}
    init: true
    restart: unless-stopped
    stop_grace_period: 45s
    user: '1000:1000'
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    pids_limit: 256
    mem_limit: ${{SEDGE_CORE_MEMORY:-1024m}}
    cpus: '${{SEDGE_CORE_CPU:-2}}'
    environment:
      NODE_ENV: production
      ASTRO_TELEMETRY_DISABLED: '1'
      HOST: 0.0.0.0
      PORT: '3000'
      SEDGE_DB: /data/blog.sqlite
      SEDGE_DATA_DIR: /data
      SEDGE_ADMIN_DIR: /app/apps/admin/dist
      SEDGE_CODE_ROOT: /app
      SEDGE_RESOURCES_FILE: /run/config/resources.yaml
      SEDGE_TARGETS_FILE: /run/config/targets.json
      SEDGE_SECURITY_KEYRING_FILE: /run/config/security-keyring.json
      SEDGE_STORAGE_SECRETS_FILE: /storage-secrets/credentials.json
      SEDGE_SEARCH_CREDENTIALS_DIR: /storage-secrets/search
      SEDGE_UPDATER_SOCKET: /updater-socket/updater.sock
      SEDGE_AUTH_ORIGINS: ${{SEDGE_AUTH_ORIGINS:?set the HTTPS admin origin}}
      ALLOWED_ORIGINS: ${{SEDGE_AUTH_ORIGINS:?set the HTTPS admin origin}}
      SEDGE_ADMIN_ORIGIN: ${{SEDGE_AUTH_ORIGINS:?set the HTTPS admin origin}}
      SEDGE_AUTH_RP_ID: ${{SEDGE_AUTH_RP_ID:?set the admin hostname}}
      # The published port is bound to loopback, so every visitor arrives from the
      # Docker bridge address. Without TRUST_PROXY the client IP resolves to that
      # bridge for everybody and all rate-limit buckets collapse into one shared
      # bucket: 60 anonymous requests would lock out login and comments for
      # everyone. Trust X-Forwarded-For from the bridge and loopback only.
      TRUST_PROXY: '1'
      TRUSTED_PROXY_CIDRS: ${{TRUSTED_PROXY_CIDRS:-127.0.0.1/32,::1/128,172.16.0.0/12}}
      SEDGE_IMAGE_REPO: ${{SEDGE_IMAGE_REPO:-{DEFAULT_REGISTRY}/sedge-core}}
      SEDGE_THEME_PREVIEW_ORIGIN: ${{SEDGE_THEME_PREVIEW_ORIGIN:-}}
      SEDGE_ASSET_AVIF: ${{SEDGE_ASSET_AVIF:-0}}
      SEDGE_NODE_MAX_OLD_SPACE_MB: ${{SEDGE_NODE_MAX_OLD_SPACE_MB:-512}}
      GOMEMLIMIT: ${{SEDGE_GO_MEMORY_TARGET:-256MiB}}
      GOMAXPROCS: ${{SEDGE_GO_MAXPROCS:-2}}
    ports:
      - '127.0.0.1:${{SEDGE_PORT:-{port}}}:3000'
    volumes:
      - ${{SEDGE_ROOT:?set the installation root}}/data:/data
      - ${{SEDGE_ROOT:?set the installation root}}/credentials:/storage-secrets
      - ${{SEDGE_ROOT:?set the installation root}}/config:/run/config:ro
      - ${{SEDGE_ROOT:?set the installation root}}/updater-socket:/updater-socket
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=128m,mode=1777
    logging:
      driver: local
      options: {{ max-size: 10m, max-file: '3' }}

  updater:
    image: ${{SEDGE_UPDATER_IMAGE:?set the updater image reference}}
    init: true
    restart: unless-stopped
    stop_grace_period: 15s
    user: '1000:1000'
    group_add:
      - '${{SEDGE_DOCKER_GID:?set the Docker socket group ID}}'
    read_only: true
    cap_drop: [ALL]
    security_opt: [no-new-privileges:true]
    pids_limit: 128
    mem_limit: 192m
    cpus: '0.25'
    environment:
      GOMEMLIMIT: 64MiB
      GOMAXPROCS: '1'
      SEDGE_UPDATER_SOCKET: /updater-socket/updater.sock
      SEDGE_COMPOSE_DIR: /compose
      SEDGE_COMPOSE_PROJECT: sedgeblog-go
      SEDGE_CORE_HEALTH_URL: http://core:3000/health
      SEDGE_IMAGE_REPO: ${{SEDGE_IMAGE_REPO:-{DEFAULT_REGISTRY}/sedge-core}}
      SEDGE_REGISTRY_USERNAME: ${{SEDGE_REGISTRY_USERNAME:-}}
      SEDGE_REGISTRY_PASSWORD: ${{SEDGE_REGISTRY_PASSWORD:-}}
      SEDGE_UPDATER_STATE: /updater-state
    volumes:
      - /var/run/docker.sock:/var/run/docker.sock
      - ${{SEDGE_ROOT:?set the installation root}}/updater-socket:/updater-socket
      - ${{SEDGE_ROOT:?set the installation root}}/updater-state:/updater-state
      - ${{SEDGE_COMPOSE_DIR:?set the compose directory}}:/compose
    tmpfs:
      - /tmp:rw,nosuid,nodev,size=16m,mode=1777
    logging:
      driver: local
      options: {{ max-size: 5m, max-file: '2' }}
'''


class Installation:
    def __init__(self, root):
        self.root = safe_root(str(root))
        self.config = self.root / 'config'
        self.data = self.root / 'data'
        self.credentials = self.root / 'credentials'
        self.socket = self.root / 'updater-socket'
        self.state = self.root / 'updater-state'
        self.compose_dir = self.root / 'compose'
        self.marker = self.root / 'installation.json'

    def directories(self):
        return (self.root, self.config, self.data, self.credentials, self.socket, self.state, self.compose_dir)

    def plan(self, origin, profile, port, images):
        return {
            'format': FORMAT,
            'root': str(self.root),
            'origin': origin,
            'profile': profile,
            'port': port,
            'images': images,
            'directories': [str(path) for path in self.directories()],
            'files': [
                str(self.config / 'resources.yaml'),
                str(self.config / 'targets.json'),
                str(self.config / 'security-keyring.json'),
                str(self.compose_dir / 'docker-compose.yml'),
                str(self.compose_dir / '.env'),
                str(self.marker),
            ],
            'warnings': warnings_for(profile, host_memory_bytes(), host_swap_bytes()),
        }

    def apply(self, plan):
        for directory in self.directories():
            directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            own(directory)
        once(self.root / 'config/resources.yaml', resource_document(plan['profile']).encode(), owner=True)
        preserve_live_file(self.root / 'config/targets.json', b'[]\n', owner=True)
        keyring = self.config / 'security-keyring.json'
        if not keyring.exists():
            key = base64.b64encode(secrets.token_bytes(32)).decode()
            once(keyring, encoded({'active': 'k1', 'keys': {'k1': key}}), owner=True)
        once(self.compose_dir / 'docker-compose.yml', compose_text(plan['origin'], plan['port']).encode(), owner=True)
        env = [
            f'SEDGE_ROOT={self.root}',
            f'SEDGE_COMPOSE_DIR={self.compose_dir}',
            f'SEDGE_CORE_IMAGE={plan["images"]["core"]}',
            f'SEDGE_UPDATER_IMAGE={plan["images"]["updater"]}',
            f'SEDGE_IMAGE_REPO={image_repo(plan["images"]["core"])}',
            f'SEDGE_AUTH_ORIGINS={plan["origin"]}',
            f'SEDGE_AUTH_RP_ID={urlsplit(plan["origin"]).hostname or ""}',
            f'SEDGE_DOCKER_GID={plan["dockerGid"]}',
            f'SEDGE_PORT={plan["port"]}',
            f'SEDGE_CORE_MEMORY={memory_m(PRESETS[plan["profile"]]["memory"])}',
            f'SEDGE_CORE_CPU={PRESETS[plan["profile"]]["cpu"]}',
            f'SEDGE_GO_MEMORY_TARGET={PRESETS[plan["profile"]]["go"]}',
            f'SEDGE_GO_MAXPROCS={ceil_cpu(PRESETS[plan["profile"]]["cpu"])}',
            f'SEDGE_NODE_MAX_OLD_SPACE_MB={PRESETS[plan["profile"]]["nodeMb"]}',
            'SEDGE_ASSET_AVIF=0',
            '',
        ]
        preserve_live_file(self.compose_dir / '.env', '\n'.join(env).encode(), owner=True)
        marker = {
            'format': FORMAT,
            'root': str(self.root),
            'origin': plan['origin'],
            'port': plan['port'],
            'profile': plan['profile'],
            'images': plan['images'],
        }
        once(self.marker, encoded(marker))


def docker_gid():
    try:
        return str(os.stat('/var/run/docker.sock').st_gid)
    except OSError as error:
        raise InstallError('需要本机 /var/run/docker.sock 才能写入编排配置') from error


def image_reference(value):
    if '=' not in value:
        raise InstallError('--image 格式为 kind=IMAGE；kind 为 core 或 updater')
    kind, reference = value.split('=', 1)
    if kind not in ROLES:
        raise InstallError('--image 的 kind 只能是 core 或 updater')
    if not re.fullmatch(r'[A-Za-z0-9._/:@-]+', reference):
        raise InstallError('镜像引用格式无效')
    return kind, reference


def main(argv=None):
    parser = argparse.ArgumentParser(prog='install.py')
    parser.add_argument('command', choices=('install', 'status', 'doctor'))
    parser.add_argument('root', nargs='?')
    parser.add_argument('--origin', default='')
    parser.add_argument('--profile', default='standard', choices=PROFILES + ('auto',))
    parser.add_argument('--port', type=int, default=3000)
    parser.add_argument('--image', action='append', default=[])
    parser.add_argument('--plan', action='store_true')
    args = parser.parse_args(argv)

    if not args.root:
        raise InstallError('需要安装目录')
    installation = Installation(args.root)
    if args.command == 'status':
        if not installation.marker.is_file():
            raise InstallError('该目录不是由本工具安装的实例')
        print(json.dumps(json.loads(installation.marker.read_text()), ensure_ascii=False, indent=2))
        return 0
    if args.command == 'doctor':
        profile = args.profile
        if installation.marker.is_file():
            profile = json.loads(installation.marker.read_text()).get('profile', profile)
        if profile == 'auto':
            profile = 'standard'
        messages = warnings_for(profile, host_memory_bytes(), host_swap_bytes())
        for message in messages:
            print('[WARN] ' + message)
        print(json.dumps({'profile': profile, 'warnings': messages, 'memory': host_memory_bytes(), 'swap': host_swap_bytes()}))
        return 0

    if not args.origin:
        raise InstallError('install 需要 --origin')
    origin = checked_origin(args.origin)
    if not (1 <= args.port <= 65535):
        raise InstallError('端口超出范围')
    profile = args.profile
    if profile == 'auto':
        memory = host_memory_bytes()
        profile = next((name for name in ('throughput', 'balanced', 'standard', 'compact') if PRESETS[name]['hostGiB'] * 1024 ** 3 <= memory), 'compact')
    images = {role: f'{DEFAULT_REGISTRY}/sedge-{role}:v0.1.0' for role in ROLES}
    for item in args.image:
        kind, reference = image_reference(item)
        images[kind] = reference
    plan = installation.plan(origin, profile, args.port, images)
    plan['dockerGid'] = docker_gid() if not args.plan else '1000'
    if args.plan:
        print(json.dumps(plan, ensure_ascii=False, indent=2, default=str))
        return 0
    installation.apply(plan)
    for message in plan['warnings']:
        print('[WARN] ' + message, file=sys.stderr)
    print(json.dumps({'installed': True, **plan}, ensure_ascii=False, indent=2, default=str))
    return 0


if __name__ == '__main__':
    try:
        sys.exit(main())
    except InstallError as error:
        print(f'错误：{error}', file=sys.stderr)
        sys.exit(1)
