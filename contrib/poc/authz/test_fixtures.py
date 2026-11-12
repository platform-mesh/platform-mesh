# Copyright The Platform Mesh Authors.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.

import json
import os
from pathlib import Path
import subprocess
import tempfile
import unittest


class FixturePublicationTests(unittest.TestCase):
    def run_fixtures(self, profile, **settings):
        with tempfile.TemporaryDirectory() as directory:
            root = Path(directory)
            executable = root / "kubectl"
            executable.write_text("""#!/usr/bin/env python3
import json, os, sys
with open(os.environ['POC_COMMAND_LOG'], 'a') as log:
    log.write(json.dumps(sys.argv[1:]) + '\\n')
if sys.argv[1:3] == ['config', 'view']:
    print('https://example.invalid/clusters/root')
if 'accounts/org-a' in sys.argv and '--ignore-not-found' in sys.argv:
    print(os.environ.get('EXISTING_CREATOR', ''))
if os.environ.get('MISSING_EXPORT') and 'apiexport/orchestrate.platform-mesh.io' in sys.argv and 'wait' in sys.argv:
    sys.exit(1)
""")
            executable.chmod(0o755)
            command_log = root / "commands.jsonl"
            environment = dict(os.environ, PATH=str(root) + os.pathsep + os.environ['PATH'],
                               KUBECONFIG=str(root / "admin.kubeconfig"), POC_COMMAND_LOG=str(command_log), **settings)
            result = subprocess.run(['bash', str(Path(__file__).with_name('fixtures.sh')), profile],
                                    env=environment, capture_output=True, text=True)
            commands = [json.loads(line) for line in command_log.read_text().splitlines()]
            return result, commands

    def test_missing_provider_api_stops_before_account_provisioning(self):
        result, commands = self.run_fixtures('authz-rbac', MISSING_EXPORT='true')
        self.assertNotEqual(result.returncode, 0, result.stdout)
        self.assertTrue(any('apiexport/orchestrate.platform-mesh.io' in command for command in commands))
        self.assertFalse(any(any(arg.startswith('accounts/') for arg in command) for command in commands))

    def test_baseline_uses_the_measured_creator_only_for_first_create(self):
        for existing in ['', 'creator', 'somebody-else']:
            with self.subTest(existing=existing):
                result, commands = self.run_fixtures('authz-baseline', EXISTING_CREATOR=existing)
                impersonated = [cmd for cmd in commands if '--as=creator' in cmd]
                if existing == '':
                    self.assertEqual(len(impersonated), 1)
                    self.assertIn('--as-group=system:authenticated', impersonated[0])
                    self.assertIn('create', impersonated[0])
                else:
                    self.assertEqual(impersonated, [])
                self.assertEqual(result.returncode == 0, existing != 'somebody-else', result.stderr)
