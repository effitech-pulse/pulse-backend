"""Проверки границ отдельного dev runtime, без Docker и секретов."""
from __future__ import annotations
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory
import preflight
import watchdog
import backup


class GuardTests(unittest.TestCase):
    def test_refuses_foreign_project_and_missing_target(self) -> None:
        for project in ('pulse-prep', 'pulse-ana03', 'deployments', ''):
            with self.assertRaises(ValueError):
                preflight.validate_target(project, '7a5bc6b9-66b9-442e-b890-281ced74cc01')
        with self.assertRaises(ValueError):
            preflight.validate_target('pulse-devstand', '')
        preflight.validate_target('pulse-devstand', '7a5bc6b9-66b9-442e-b890-281ced74cc01')

    def test_port_owner_requires_own_compose_label(self) -> None:
        self.assertFalse(preflight.owns_port(8118, [{'project':'pulse-prep', 'ports':[8118]}], 'pulse-devstand'))
        self.assertTrue(preflight.owns_port(8118, [{'project':'pulse-devstand', 'ports':[8118]}], 'pulse-devstand'))

    def test_restore_requires_distinct_target_and_no_foreign_volume(self) -> None:
        with self.assertRaises(ValueError):
            backup.validate_restore('pulse-devstand', 'pulse-devstand', ['pulse-devstand_postgres'])
        with self.assertRaises(ValueError):
            backup.validate_restore('pulse-devstand', 'pulse-devstand-restore', ['pulse-prep_prep-postgres'])
        backup.validate_restore('pulse-devstand', 'pulse-devstand-restore', ['pulse-devstand-restore_postgres'])

    def test_watchdog_stops_at_disk_or_growth_and_unobservable(self) -> None:
        gib = 1024**3
        self.assertIsNone(watchdog.cutoff(9*gib, gib, 0))
        self.assertEqual(watchdog.cutoff(7*gib, 0, 0), 'host_disk_low')
        self.assertEqual(watchdog.cutoff(9*gib, 2*gib, 0), 'own_store_growth')
        self.assertEqual(watchdog.cutoff(9*gib, None, 0), 'unobservable')

    def test_unobservable_engine_latches_cutoff_before_stop_attempt(self) -> None:
        import json
        import os
        from unittest.mock import patch
        with TemporaryDirectory() as directory:
            state=Path(directory)/'watchdog.json'
            with patch.dict(os.environ,{'COMPOSE_PROJECT_NAME':'pulse-devstand'}), patch('sys.argv',['watchdog','--state',str(state),'--once']), patch.object(watchdog,'store_bytes',side_effect=RuntimeError('unavailable')), patch.object(watchdog,'run',side_effect=RuntimeError('unavailable')):
                watchdog.main()
            self.assertEqual(json.loads(state.read_text())['stopped_reason'],'unobservable')

    def test_source_identity_changes_on_untracked_content(self) -> None:
        import subprocess
        with TemporaryDirectory() as directory:
            path=Path(directory)
            subprocess.run(['git','init','-q',directory],check=True)
            subprocess.run(['git','-C',directory,'-c','user.name=test','-c','user.email=test@invalid','commit','--allow-empty','-qm','baseline'],check=True)
            first=preflight.source_identity(path)
            (path/'source.py').write_text('first')
            second=preflight.source_identity(path)
            (path/'source.py').write_text('second')
            third=preflight.source_identity(path)
            self.assertNotEqual(first['dirty_sha256'],second['dirty_sha256'])
            self.assertNotEqual(second['dirty_sha256'],third['dirty_sha256'])
            self.assertEqual(first['sha'],third['sha'])

    def test_private_path_rejects_permissive_file(self) -> None:
        with TemporaryDirectory() as directory:
            p = Path(directory)/'private.env'; p.write_text('opaque')
            p.chmod(0o644)
            with self.assertRaises(ValueError): preflight.private_file(p)
            p.chmod(0o600); preflight.private_file(p)

if __name__ == '__main__': unittest.main()
