import unittest
from unittest.mock import MagicMock, patch

import release


SERVICE = "omnichannel-booking-assistant"
OLD = f"{SERVICE}-old"
CANDIDATE = f"{SERVICE}-r0123456789"
TAG = "probe-0123456789"
COMMIT = "abcdef0" * 5 + "12345"
BUILD = "01234567-89ab-4321-8765-0123456789ab"


def snapshot(generation="12", old_percent=100):
    return {
        "generation": generation,
        "latestReadyRevision": CANDIDATE,
        "traffic": [
            {"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": OLD, "percent": 100},
            {"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": CANDIDATE, "tag": TAG},
            {"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": OLD, "tag": "staff-preview"},
        ],
        "trafficStatuses": [
            {"revision": OLD, "percent": old_percent},
            {"revision": CANDIDATE, "percent": 100 - old_percent},
            {"revision": CANDIDATE, "tag": TAG, "uri": "https://candidate.example.test"},
        ],
    }


class ReleaseTests(unittest.TestCase):
    def execute(self, run):
        release.deploy(run, "project", "region", SERVICE, "owner/repo", COMMIT, BUILD, "registry/image")

    @patch("release.require_tip")
    @patch("release.probe_candidate")
    @patch("release.subprocess.run")
    def test_probe_precedes_the_single_traffic_update(self, deploy, probe, tip):
        run = MagicMock()
        calls = MagicMock()
        calls.attach_mock(probe, "probe")
        calls.attach_mock(run.set_traffic, "promote")
        before, staged, ready = snapshot(), snapshot(), snapshot()
        run.read.side_effect = [before, staged, ready, snapshot(old_percent=0)]
        self.execute(run)
        self.assertEqual([call[0] for call in calls.mock_calls], ["probe", "promote"])
        self.assertEqual(tip.call_count, 2)
        run.remove_probe_tag.assert_not_called()
        deploy.assert_called_once()
        self.assertIn("--no-traffic", deploy.call_args.args[0])
        self.assertIn(f"--tag={TAG}", deploy.call_args.args[0])
        self.assertLessEqual(len(SERVICE) + len(TAG), 46)
        self.assertEqual(run.set_traffic.call_args.args, (ready, [
            {"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": OLD, "tag": "staff-preview"},
            {"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": CANDIDATE, "percent": 100},
        ]))

    @patch("release.require_tip")
    @patch("release.probe_candidate")
    @patch("release.subprocess.run")
    def test_concurrent_service_update_preserves_existing_traffic(self, deploy, probe, tip):
        run = MagicMock()
        run.read.side_effect = [snapshot(), snapshot(), snapshot(generation="13")]
        with self.assertRaisesRegex(release.ReleaseError, "changed while the candidate"):
            self.execute(run)
        run.set_traffic.assert_not_called()
        run.remove_probe_tag.assert_called_once_with(TAG)

    @patch("release.require_tip")
    @patch("release.probe_candidate")
    @patch("release.subprocess.run")
    def test_superseded_build_cannot_promote(self, deploy, probe, tip):
        tip.side_effect = [None, release.ReleaseError("superseded")]
        run = MagicMock()
        run.read.side_effect = [snapshot(), snapshot(), snapshot()]
        with self.assertRaisesRegex(release.ReleaseError, "superseded"):
            self.execute(run)
        run.set_traffic.assert_not_called()
        run.remove_probe_tag.assert_called_once_with(TAG)

    @patch("release.require_tip")
    @patch("release.probe_candidate")
    @patch("release.subprocess.run")
    def test_unhealthy_candidate_cannot_promote(self, deploy, probe, tip):
        probe.side_effect = release.ReleaseError("unhealthy")
        run = MagicMock()
        run.read.side_effect = [snapshot(), snapshot()]
        with self.assertRaisesRegex(release.ReleaseError, "unhealthy"):
            self.execute(run)
        run.set_traffic.assert_not_called()
        run.remove_probe_tag.assert_called_once_with(TAG)

    @patch("release.get_json")
    @patch("release.subprocess.check_output", return_value="token\n")
    def test_traffic_patch_is_conditional_and_only_updates_traffic(self, token, request):
        request.return_value = {"done": True}
        run = release.CloudRun("project", "region", "booking")
        current = snapshot()
        current["etag"] = "current-etag"
        traffic = release.promotion_traffic(current, CANDIDATE, TAG)
        run.set_traffic(current, traffic)
        request.assert_called_once_with(
            "https://run.googleapis.com/v2/projects/project/locations/region/services/booking?updateMask=traffic",
            token="token", body={"name": run.name, "etag": "current-etag", "traffic": traffic},
        )
