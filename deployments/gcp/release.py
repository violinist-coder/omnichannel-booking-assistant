"""Deploy an immutable Cloud Run image and promote it with one traffic update."""

import json
import os
import re
import subprocess
import time
from collections import Counter
from pathlib import Path
from urllib.error import HTTPError, URLError
from urllib.request import Request, urlopen


class ReleaseError(RuntimeError):
    pass


def get_json(url, *, token=None, body=None):
    headers = {"Accept": "application/json", "User-Agent": "booking-assistant-release"}
    if token:
        headers["Authorization"] = f"Bearer {token}"
    if body is not None:
        headers["Content-Type"] = "application/json"
    request = Request(
        url, data=None if body is None else json.dumps(body).encode(),
        headers=headers, method="GET" if body is None else "PATCH",
    )
    try:
        with urlopen(request, timeout=20) as response:
            return json.load(response)
    except HTTPError as error:
        if error.code in (409, 412):
            raise ReleaseError("Cloud Run changed during the release. Run a fresh build.") from error
        raise


def revision_name(resource):
    return resource.rsplit("/", 1)[-1]


def serving_traffic(service):
    distribution = Counter()
    for target in service.get("trafficStatuses", []):
        if target.get("percent", 0) > 0:
            distribution[revision_name(target["revision"])] += target["percent"]
    if sum(distribution.values()) != 100:
        raise ReleaseError("Cloud Run does not report a complete traffic allocation.")
    return distribution


def promotion_traffic(service, candidate, candidate_tag):
    # Retain unrelated tagged URLs at zero percent. Replace the public traffic
    # allocation and remove our probe tag in the same API operation.
    retained = [
        {key: target[key] for key in ("type", "revision", "tag") if key in target}
        for target in service.get("traffic", [])
        if target.get("tag") and target["tag"] != candidate_tag
    ]
    return retained + [{"type": "TRAFFIC_TARGET_ALLOCATION_TYPE_REVISION", "revision": candidate, "percent": 100}]


class CloudRun:
    api = "https://run.googleapis.com/v2"

    def __init__(self, project, region, service):
        self.name = f"projects/{project}/locations/{region}/services/{service}"
        self.token = subprocess.check_output(["gcloud", "auth", "print-access-token"], text=True).strip()

    def read(self):
        return get_json(f"{self.api}/{self.name}", token=self.token)

    def set_traffic(self, snapshot, traffic):
        etag = snapshot.get("etag")
        if not etag:
            raise ReleaseError("Cloud Run did not provide a concurrency token.")
        operation = get_json(
            f"{self.api}/{self.name}?updateMask=traffic", token=self.token,
            body={"name": self.name, "etag": etag, "traffic": traffic},
        )
        for _ in range(60):
            if operation.get("done"):
                if operation.get("error"):
                    raise ReleaseError(f"Cloud Run rejected the traffic update: {operation['error']['message']}")
                return
            time.sleep(2)
            operation = get_json(f"{self.api}/{operation['name']}", token=self.token)
        raise ReleaseError("Cloud Run did not confirm the traffic update before the deadline.")

    def remove_probe_tag(self, tag):
        snapshot = self.read()
        traffic = snapshot.get("traffic", [])
        probe = next((target for target in traffic if target.get("tag") == tag), None)
        if probe is None:
            return
        if snapshot.get("reconciling") or probe.get("percent", 0) != 0:
            raise ReleaseError(f"Could not safely remove the probe tag {tag}.")
        self.set_traffic(snapshot, [target for target in traffic if target.get("tag") != tag])


def require_tip(repository, commit):
    ref = get_json(f"https://api.github.com/repos/{repository}/git/ref/heads/main")
    if ref["object"]["sha"] != commit:
        raise ReleaseError("This build no longer matches the fork's main branch.")


def probe_candidate(url, version):
    if not url.startswith("https://"):
        raise ReleaseError("Cloud Run returned an invalid candidate URL.")
    for attempt in range(10):
        try:
            response = get_json(f"{url}/health")
            if response.get("status") == "ok" and response.get("version") == version:
                return
        except (URLError, ValueError):
            pass
        if attempt < 9:
            time.sleep(2)
    raise ReleaseError(f"The zero-traffic candidate did not report healthy version {version}.")


def deploy(run, project, region, service, repository, commit, build_id, image):
    version = commit[:7]
    nonce = build_id.replace("-", "")[:10]
    candidate = f"{service}-r{nonce}"
    tag = f"candidate-{version}-{nonce}"
    require_tip(repository, commit)
    initial = run.read()
    if initial.get("reconciling"):
        raise ReleaseError("Cloud Run is applying another update. Run a fresh build.")
    previous = serving_traffic(initial)

    try:
        subprocess.run([
            "gcloud", "run", "deploy", service, f"--project={project}", f"--region={region}",
            f"--image={image}", f"--revision-suffix=r{nonce}", "--no-traffic", f"--tag={tag}",
            f"--update-env-vars=BUILD_VERSION={version}", "--quiet",
        ], check=True)
        staged = run.read()
        target = next((item for item in staged.get("trafficStatuses", []) if item.get("tag") == tag), {})
        if (revision_name(target.get("revision", "")) != candidate or target.get("percent", 0) != 0
                or serving_traffic(staged) != previous):
            raise ReleaseError("The candidate is not isolated from the serving traffic.")
        probe_candidate(target.get("uri", ""), version)

        snapshot = run.read()
        if (snapshot.get("reconciling")
                or snapshot.get("generation") != staged.get("generation")
                or revision_name(snapshot.get("latestReadyRevision", "")) != candidate
                or serving_traffic(snapshot) != previous):
            raise ReleaseError("Traffic or service configuration changed while the candidate was tested.")
        require_tip(repository, commit)
        run.set_traffic(snapshot, promotion_traffic(snapshot, candidate, tag))
        if serving_traffic(run.read()) != {candidate: 100}:
            raise ReleaseError("Cloud Run did not report the expected traffic allocation.")
        print(f"Promoted {candidate} ({commit}) to 100% traffic.")
    except Exception:
        try:
            run.remove_probe_tag(tag)
        except (ReleaseError, URLError) as cleanup_error:
            print(f"Candidate cleanup: {cleanup_error}")
        raise


def main():
    project, region, service, repository, commit, build_id, registry = (
        os.environ[name] for name in (
            "RELEASE_PROJECT", "RELEASE_REGION", "RELEASE_SERVICE", "RELEASE_REPO",
            "RELEASE_COMMIT", "RELEASE_BUILD_ID", "RELEASE_REGISTRY",
        )
    )
    image = Path(".release-image").read_text().strip()
    prefix = f"{region}-docker.pkg.dev/{project}/{registry}/{service}"
    if not re.fullmatch(re.escape(prefix) + r"@sha256:[0-9a-f]{64}", image):
        raise ReleaseError("The pushed image does not match the expected immutable registry reference.")
    if not re.fullmatch(r"[0-9a-f]{40}", commit) or not re.fullmatch(r"[0-9a-f-]{36}", build_id):
        raise ReleaseError("Cloud Build did not supply a valid commit and build ID.")
    deploy(CloudRun(project, region, service), project, region, service, repository, commit, build_id, image)


if __name__ == "__main__":
    main()
