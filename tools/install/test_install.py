#!/usr/bin/env python3
"""Installer safety and idempotency checks; never invokes Docker."""
import contextlib
import importlib.util
import io
import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

spec = importlib.util.spec_from_file_location('sedge_install', Path(__file__).with_name('install.py'))
install = importlib.util.module_from_spec(spec)
spec.loader.exec_module(install)


class InstallerTests(unittest.TestCase):
    def test_copied_standalone_installer_can_show_plan(self):
        with tempfile.TemporaryDirectory() as temporary, patch.object(
            install, '__file__', '/install.py'
        ), patch(
            'sys.argv',
            ['install.py', 'install', str((Path(temporary) / 'sedgeblog').resolve()), '--origin', 'http://localhost:3000', '--plan'],
        ), contextlib.redirect_stdout(io.StringIO()) as output:
            install.main()
        plan = json.loads(output.getvalue())
        self.assertEqual(plan['root'], str(Path(temporary).resolve() / 'sedgeblog'))
        self.assertEqual(plan['profile'], 'standard')

    def test_origins_and_root_reject_unsafe_inputs(self):
        for value in (
            'http://public.example',
            'https://x.example/',
            'https://u:p@x.example',
            'https://x.example?token=x',
            'file:///tmp/a',
        ):
            with self.subTest(value=value), self.assertRaises(install.InstallError):
                install.checked_origin(value)
        self.assertEqual(install.checked_origin('http://localhost:3000'), 'http://localhost:3000')
        self.assertEqual(install.checked_origin('http://[::1]:3000'), 'http://[::1]:3000')
        self.assertEqual(install.checked_origin('https://admin.example'), 'https://admin.example')
        for value in ('/', '/opt', '/opt/../etc', '/opt/my site', '/opt/$(cmd)', 'relative'):
            with self.subTest(value=value), self.assertRaises(install.InstallError):
                install.safe_root(value)

    def test_existing_files_and_symlinks_are_preserved(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = Path(temporary).resolve()
            path = root / 'config'
            install.once(path, b'old')
            install.once(path, b'old')
            with self.assertRaises(install.InstallError):
                install.once(path, b'new')
            link = root / 'link'
            link.symlink_to(path)
            with self.assertRaises(install.InstallError):
                install.atomic(link, b'new')
            self.assertEqual(path.read_bytes(), b'old')

    def test_warnings_never_raise_and_never_change_exit(self):
        messages = install.warnings_for('standard', 1024 ** 3, 0)
        self.assertTrue(any('低于' in message for message in messages))
        self.assertTrue(any('swap' in message for message in messages))
        self.assertEqual(install.warnings_for('throughput', 64 * 1024 ** 3, 8 * 1024 ** 3), [])
        with tempfile.TemporaryDirectory() as temporary, patch.object(
            install, 'host_memory_bytes', return_value=512 * 1024 ** 2
        ), patch.object(install, 'host_swap_bytes', return_value=0), contextlib.redirect_stdout(
            io.StringIO()
        ) as output:
            self.assertEqual(install.main(['doctor', str((Path(temporary) / 'sedgeblog').resolve())]), 0)
        self.assertIn('warnings', output.getvalue())

    def test_plan_writes_nothing_and_apply_is_idempotent(self):
        with tempfile.TemporaryDirectory() as temporary:
            root = (Path(temporary) / 'sedgeblog').resolve()
            with patch.object(install, 'docker_gid', return_value='999'):
                plan = json.loads(
                    json.dumps(
                        install.Installation(root).plan(
                            'https://admin.example', 'compact', 3000, {'core': 'registry/core:v1.2.3', 'updater': 'registry/updater:v1.2.3'}
                        )
                    )
                )
                self.assertFalse(root.exists())
                
                plan['dockerGid'] = '999'
                install.Installation(root).apply(plan)
                self.assertTrue((root / 'config/resources.yaml').is_file())
                self.assertTrue((root / 'config/security-keyring.json').is_file())
                self.assertTrue((root / 'compose/docker-compose.yml').is_file())
                env = (root / 'compose/.env').read_text()
                self.assertIn('SEDGE_CORE_IMAGE=registry/core:v1.2.3', env)
                self.assertIn('SEDGE_DOCKER_GID=999', env)
                self.assertIn('SEDGE_NODE_MAX_OLD_SPACE_MB=384', env)
                keyring = json.loads((root / 'config/security-keyring.json').read_text())
                self.assertEqual(len(__import__('base64').b64decode(keyring['keys'][keyring['active']])), 32)
                # A second apply must not rewrite or mutate anything.
                before = (root / 'compose/.env').read_bytes()
                install.Installation(root).apply(plan)
                self.assertEqual((root / 'compose/.env').read_bytes(), before)
                marker = json.loads((root / 'installation.json').read_text())
                self.assertEqual(marker['root'], str(root))
                self.assertEqual(marker['profile'], 'compact')

    def test_image_repo_handles_digests_and_rerun_preserves_live_env_and_targets(self):
        self.assertEqual(
            install.image_repo('docker.cnb.cool/sorkai/sedgeblog/sedge-core:v1.2.3@sha256:abcdef01'),
            'docker.cnb.cool/sorkai/sedgeblog/sedge-core',
        )
        self.assertEqual(
            install.image_repo('localhost:5000/sedge-core@sha256:abcdef01'),
            'localhost:5000/sedge-core',
        )
        self.assertEqual(install.memory_m('768MiB'), '768m')
        self.assertEqual(install.memory_m('1GiB'), '1024m')
        self.assertEqual(install.ceil_cpu(1.5), 2)
        self.assertEqual(install.ceil_cpu(0.5), 1)
        with tempfile.TemporaryDirectory() as temporary:
            root = (Path(temporary) / 'sedgeblog').resolve()
            plan = json.loads(
                json.dumps(
                    install.Installation(root).plan(
                        'https://admin.example',
                        'standard',
                        3000,
                        {
                            'core': 'registry:5000/sedge-core:v1.2.3@sha256:abcdef01',
                            'updater': 'registry:5000/sedge-updater:v1.2.3',
                        },
                    )
                )
            )
            plan['dockerGid'] = '999'
            install.Installation(root).apply(plan)
            self.assertTrue((root / 'updater-state').is_dir())
            env_text = (root / 'compose/.env').read_text()
            self.assertIn('SEDGE_IMAGE_REPO=registry:5000/sedge-core', env_text)
            self.assertIn('SEDGE_CORE_MEMORY=1024m', env_text)
            self.assertIn('SEDGE_GO_MAXPROCS=2', env_text)
            self.assertIn('SEDGE_NODE_MAX_OLD_SPACE_MB=512', env_text)

            # Simulate updater mutating .env and admin writing targets.json; rerun preserves them.
            mutated_env = env_text.replace(':v1.2.3@sha256:abcdef01', ':v1.2.4')
            (root / 'compose/.env').write_text(mutated_env)
            (root / 'config/targets.json').write_text('[{"id":"t1"}]\n')
            install.Installation(root).apply(plan)
            self.assertEqual((root / 'compose/.env').read_text(), mutated_env)
            self.assertEqual((root / 'config/targets.json').read_text(), '[{"id":"t1"}]\n')


if __name__ == '__main__':
    unittest.main()
