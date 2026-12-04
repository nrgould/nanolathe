"""The fork's installer manifest names its own installers' hashes.

install.sh verifies a self-update against installer_sh_sha256 in
tools/installer/release.txt, so editing an installer without refreshing the
manifest would leave every player on their current build.
"""
import hashlib
from pathlib import Path
import unittest

HERE = Path(__file__).resolve().parent


def manifest():
    entries = {}
    for line in (HERE / "release.txt").read_text().splitlines():
        key, _, value = line.partition("=")
        entries[key] = value
    return entries


class ReleaseManifestTest(unittest.TestCase):
    def test_installer_hashes_match(self):
        m = manifest()
        for key, name in (("installer_sh_sha256", "install.sh"), ("installer_ps1_sha256", "install.ps1")):
            actual = hashlib.sha256((HERE / name).read_bytes()).hexdigest()
            self.assertEqual(m.get(key), actual, f"{key} is stale: run sha256 on tools/installer/{name}")


if __name__ == "__main__":
    unittest.main()
