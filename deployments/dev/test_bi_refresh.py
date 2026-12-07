"""Восстановление прежней публикации при сбое после BI commit, без Docker."""
from __future__ import annotations
from pathlib import Path
from tempfile import TemporaryDirectory
import unittest
from bi_refresh import refresh

OLD='7a5bc6b9-66b9-442e-b890-281ced74cc01'
NEW='8b5bc6b9-66b9-442e-b890-281ced74cc02'

class Runtime:
    def __init__(self,previous=OLD,fail='start'):
        self.pointer=previous;self.services={'superset','bi-gateway'} if previous else set()
        self.charts={17:{'name':'manual copy','layout':'user-owned'}}
        self.fail=fail;self.initializations=0
    def current(self):return self.pointer
    def running(self):return set(self.services)
    def stop(self):self.services.clear()
    def export(self):
        if self.fail in {'export','rollback'}:raise RuntimeError('export failed')
        return '/private/new/manifest.json'
    def load(self,path):self.pointer=NEW;return NEW
    def initialize(self):
        self.initializations+=1
        if self.fail=='bootstrap':raise RuntimeError('bootstrap failed')
    def start(self):
        if self.fail=='start':raise RuntimeError('new startup failed')
        self.services={'superset','bi-gateway'}
    def restore(self,previous):
        if self.fail=='rollback':raise RuntimeError('rollback unavailable')
        self.pointer=previous
    def resume(self,services):self.services=set(services)

class RefreshTests(unittest.TestCase):
    def test_failed_refresh_restores_pointer_gateway_receipt_and_user_charts(self):
        with TemporaryDirectory() as directory:
            private=Path(directory);receipt=private/'bi-publication.txt';receipt.write_text(OLD+'\n')
            runtime=Runtime()
            with self.assertRaisesRegex(RuntimeError,'new startup'):
                refresh(runtime,private)
            self.assertEqual(runtime.pointer,OLD)
            self.assertEqual(runtime.services,{'superset','bi-gateway'})
            self.assertEqual(receipt.read_text(),OLD+'\n')
            self.assertEqual(runtime.charts,{17:{'name':'manual copy','layout':'user-owned'}})
            self.assertEqual(runtime.initializations,0)

    def test_first_publication_bootstrap_failure_remains_explicitly_unavailable(self):
        with TemporaryDirectory() as directory:
            private=Path(directory);runtime=Runtime(None,'bootstrap')
            with self.assertRaisesRegex(RuntimeError,'bootstrap failed'):
                refresh(runtime,private)
            self.assertIsNone(runtime.pointer)
            self.assertEqual(runtime.services,set())
            self.assertFalse((private/'bi-publication.txt').exists())
            self.assertEqual(runtime.initializations,1)

    def test_successful_refresh_preserves_metadata_and_atomically_replaces_receipt(self):
        with TemporaryDirectory() as directory:
            private=Path(directory);(private/'bi-publication.txt').write_text(OLD+'\n');runtime=Runtime(fail=None)
            self.assertEqual(refresh(runtime,private),NEW)
            self.assertEqual((private/'bi-publication.txt').read_text(),NEW+'\n')
            self.assertEqual(runtime.initializations,0)
            self.assertEqual(runtime.charts[17]['layout'],'user-owned')

    def test_precommit_failure_resumes_old_services_without_metadata_changes(self):
        with TemporaryDirectory() as directory:
            private=Path(directory);(private/'bi-publication.txt').write_text(OLD+'\n');runtime=Runtime(fail='export')
            with self.assertRaisesRegex(RuntimeError,'export failed'):refresh(runtime,private)
            self.assertEqual(runtime.pointer,OLD)
            self.assertEqual(runtime.services,{'superset','bi-gateway'})
            self.assertEqual((private/'bi-publication.txt').read_text(),OLD+'\n')
            self.assertEqual(runtime.initializations,0)

    def test_failed_recovery_disables_automatic_bi_resume(self):
        with TemporaryDirectory() as directory:
            private=Path(directory);(private/'bi-publication.txt').write_text(OLD+'\n');runtime=Runtime(fail='rollback')
            with self.assertRaisesRegex(RuntimeError,'explicit recovery required'):refresh(runtime,private)
            self.assertEqual(runtime.services,set())
            self.assertFalse((private/'bi-publication.txt').exists())
            self.assertEqual((private/'bi-publication.recovery-required').read_text(),OLD+'\n')
