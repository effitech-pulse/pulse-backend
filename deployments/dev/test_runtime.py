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

    def test_release_ref_drift_does_not_inspect_old_reference(self) -> None:
        from unittest.mock import patch
        frozen={'images':{'backend':{'reference':'approved:locked','id':'sha256:approved'}},'configuration_sha256':'c'*64}
        with patch.object(preflight,'run',return_value='sha256:approved'):
            with self.assertRaisesRegex(ValueError,'image selection'):
                preflight.verify_release_selection(frozen,{'backend':'foreign:changed'},'c'*64)

    def test_release_rebound_current_tag_and_configuration_drift_fail_closed(self) -> None:
        from unittest.mock import patch
        frozen={'images':{'backend':{'reference':'approved:locked','id':'sha256:approved'}},'configuration_sha256':'c'*64}
        with patch.object(preflight,'run',return_value='sha256:changed'):
            with self.assertRaisesRegex(ValueError,'image changed'):
                preflight.verify_release_selection(frozen,{'backend':'approved:locked'},'c'*64)
        with patch.object(preflight,'run',return_value='sha256:approved'):
            with self.assertRaisesRegex(ValueError,'configuration changed'):
                preflight.verify_release_selection(frozen,{'backend':'approved:locked'},'d'*64)

    def test_effective_configuration_digest_changes_without_exporting_secrets(self) -> None:
        import json
        from unittest.mock import patch
        config={'services':{'backend':{'image':'approved:locked','environment':{'KEY':'synthetic-secret','FEATURE':'off'}}}}
        with patch.object(preflight,'run',return_value=json.dumps(config)):
            first=preflight.runtime_selection(Path('/private/dev.env'),'pulse-devstand')
        config['services']['backend']['environment']['FEATURE']='on'
        with patch.object(preflight,'run',return_value=json.dumps(config)):
            second=preflight.runtime_selection(Path('/private/dev.env'),'pulse-devstand')
        self.assertNotEqual(first[1],second[1])
        self.assertNotIn('synthetic-secret',json.dumps(first))
        self.assertEqual(first[0],{'backend':'approved:locked'})

    def test_configuration_selects_all_profiles_for_pins_and_capacity(self) -> None:
        import json
        from unittest.mock import patch
        config={'services':{'backend':{'image':'core:locked','mem_limit':100},'superset':{'image':'bi:locked','mem_limit':200},'grafana':{'image':'o2:locked','mem_limit':300}}}
        with patch.object(preflight,'run',return_value=json.dumps(config)) as run:
            self.assertEqual(preflight.profile_capacity(Path('/private/dev.env'),'pulse-devstand'),600)
            args=run.call_args.args[0]
            self.assertEqual([args[index+1] for index,value in enumerate(args) if value=='--profile'],['analytics','observability','live'])
        with patch.object(preflight,'run',return_value=json.dumps(config)):
            refs,_=preflight.runtime_selection(Path('/private/dev.env'),'pulse-devstand')
            self.assertEqual(set(refs),{'backend','superset','grafana'})

    def test_foreign_usage_plus_requested_caps_needs_two_gib_headroom(self) -> None:
        gib=1024**3
        with self.assertRaisesRegex(ValueError,'headroom'):
            preflight.admit_memory(16*gib,[{'id':'foreign','project':'pulse-prep','running':True}],{'foreign':8*gib},12*gib,'pulse-devstand')
        # Own running RSS is replaced by reserved caps, not added a second time.
        result=preflight.admit_memory(20*gib,[{'id':'foreign','project':'pulse-prep','running':True},{'id':'own','project':'pulse-devstand','running':True}],{'foreign':4*gib,'own':8*gib},12*gib,'pulse-devstand')
        self.assertEqual(result['headroom_bytes'],4*gib)
        with self.assertRaisesRegex(ValueError,'unobservable'):
            preflight.admit_memory(20*gib,[{'id':'foreign','project':'pulse-prep','running':True}],{},12*gib,'pulse-devstand')

    def test_private_path_rejects_permissive_file(self) -> None:
        with TemporaryDirectory() as directory:
            p = Path(directory)/'private.env'; p.write_text('opaque')
            p.chmod(0o644)
            with self.assertRaises(ValueError): preflight.private_file(p)
            p.chmod(0o600); preflight.private_file(p)

if __name__ == '__main__': unittest.main()
