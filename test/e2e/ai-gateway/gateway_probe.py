"""Exercise Envoy AI Gateway behavior for the Instances in 00-instances.yaml.

Requests go through the real Gateway Service (port-forwarded from the runner)
with the credentials each Instance publishes in its connection Secret.
"""

import base64
import datetime
import json
import os
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.request

NS = os.environ["NAMESPACE"]
QUOTA, OPEN, SLOW = "gw-quota", "gw-open", "gw-slow"
GATEWAY = os.environ.get("AI_GATEWAY_NAME", "provider-kserve-ai-gateway")


def kubectl(*args, namespace=NS):
    cmd = ["kubectl"] + (["-n", namespace] if namespace else []) + list(args)
    return subprocess.run(cmd, check=True, capture_output=True, text=True).stdout


def connection(instance):
    secret = kubectl("get", f"instance/{instance}", "-o", "jsonpath={.status.connectionSecretRef.name}")
    data = json.loads(kubectl("get", f"secret/{secret}", "-o", "json"))["data"]
    return {k: base64.b64decode(v).decode() for k, v in data.items()}


def apply_json(obj):
    cmd = ["kubectl", "-n", NS, "apply", "-f", "-"]
    subprocess.run(cmd, check=True, input=json.dumps(obj), capture_output=True, text=True)


def key_secret(name, instance, key_id, key, owner_kind="user", owner_name=None,
               state=None, expires_at=None):
    inst = json.loads(kubectl("get", f"instance/{instance}", "-o", "json"))
    annotations = {
        "kserve.providers.openeverest.io/ai-gateway-key-id": key_id,
        "kserve.providers.openeverest.io/ai-gateway-models": f"{NS}/{instance}",
    }
    if state is not None:
        annotations["kserve.providers.openeverest.io/ai-gateway-key-state"] = state
    if expires_at is not None:
        annotations["kserve.providers.openeverest.io/ai-gateway-key-expires-at"] = expires_at
    return {
        "apiVersion": "v1",
        "kind": "Secret",
        "metadata": {
            "name": name,
            "namespace": NS,
            "labels": {
                "kserve.providers.openeverest.io/ai-gateway-key": "true",
                "kserve.providers.openeverest.io/ai-gateway-key-owner-kind": owner_kind,
                "kserve.providers.openeverest.io/ai-gateway-key-owner-name": owner_name or name,
                "app.kubernetes.io/managed-by": "provider-kserve-e2e",
            },
            "annotations": annotations,
            "ownerReferences": [{
                "apiVersion": "core.openeverest.io/v1alpha1",
                "kind": "Instance",
                "name": instance,
                "uid": inst["metadata"]["uid"],
            }],
        },
        "type": "Opaque",
        "stringData": {"api_key": key},
    }


def wait_for(description, fn, attempts=60, delay=2):
    last = None
    for _ in range(attempts):
        try:
            result = fn()
            if result:
                return result
            last = f"{description}: condition not met"
        except Exception as exc:  # noqa: BLE001 - retried and reported below
            last = f"{description}: {exc}"
        time.sleep(delay)
    raise AssertionError(last)


class Gateway:
    """Port-forward to the Envoy Service, reconnecting when the proxy Pod changes.

    Envoy AI Gateway injects its ext-proc sidecar only while AI routes exist, so
    the first route on a Gateway rolls the Envoy Deployment and kills any
    port-forward pinned to the old Pod.
    """

    def __init__(self):
        services = json.loads(kubectl(
            "get", "service", "-A", "-o", "json",
            "-l", f"gateway.envoyproxy.io/owning-gateway-name={GATEWAY}",
            namespace=None))["items"]
        if len(services) != 1:
            raise AssertionError(f"expected one Envoy Service for {GATEWAY}, got {len(services)}")
        self.svc = services[0]["metadata"]
        self.proc = None
        self.connect()

    def connect(self):
        self.close()
        with socket.socket() as s:
            s.bind(("127.0.0.1", 0))
            self.port = s.getsockname()[1]
        self.proc = subprocess.Popen(
            ["kubectl", "-n", self.svc["namespace"], "port-forward",
             f"service/{self.svc['name']}", f"{self.port}:80"],
            stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
        time.sleep(2)

    def chat(self, model, key):
        """Return (status, body); retries only connection failures."""
        for _ in range(60):
            try:
                return self._chat(model, key)
            except (urllib.error.URLError, ConnectionError, TimeoutError):
                time.sleep(3)
                self.connect()
        return self._chat(model, key)

    def _chat(self, model, key):
        headers = {"Content-Type": "application/json"}
        if key is not None:
            headers["Authorization"] = f"Bearer {key}"
        body = json.dumps({
            "model": model,
            "messages": [{"role": "user", "content": "hello there friend"}],
        }).encode()
        req = urllib.request.Request(
            f"http://127.0.0.1:{self.port}/v1/chat/completions", data=body, headers=headers)
        try:
            with urllib.request.urlopen(req, timeout=30) as resp:
                return resp.status, resp.read().decode()
        except urllib.error.HTTPError as err:
            return err.code, err.read().decode()

    def stream(self, model, key):
        """Stream one completion; return (seconds, whether it ended with [DONE])."""
        req = urllib.request.Request(
            f"http://127.0.0.1:{self.port}/v1/chat/completions",
            data=json.dumps({
                "model": model, "stream": True,
                "messages": [{"role": "user", "content": "hello there friend"}],
            }).encode(),
            headers={"Content-Type": "application/json", "Authorization": f"Bearer {key}"})
        start = time.monotonic()
        with urllib.request.urlopen(req, timeout=120) as resp:
            body = resp.read().decode()
        return time.monotonic() - start, body.rstrip().endswith("data: [DONE]")

    def expect(self, model, key, status, attempts=60):
        def check():
            got, body = self.chat(model, key)
            if got != status:
                raise AssertionError(f"{model}: want HTTP {status}, got {got}: {body[:200]}")
            return body or True
        return wait_for(f"{model} -> {status}", check, attempts=attempts)

    def close(self):
        if self.proc and self.proc.poll() is None:
            self.proc.terminate()
            self.proc.wait()


def main():
    quota, open_ = connection(QUOTA), connection(OPEN)
    for name, conn in ((QUOTA, quota), (OPEN, open_)):
        missing = {"uri", "username", "password", "model"} - conn.keys()
        if missing:
            raise AssertionError(f"{name} connection Secret lacks {sorted(missing)}")
        if conn["model"] != name or not conn["uri"].endswith("/v1"):
            raise AssertionError(f"{name} connection details: uri={conn['uri']} model={conn['model']}")
    if quota["password"] == open_["password"] or quota["username"] == open_["username"]:
        raise AssertionError("Instances share an API key")

    gw = Gateway()
    try:
        body = json.loads(gw.expect(OPEN, open_["password"], 200))
        if body.get("model") != OPEN or not body.get("usage", {}).get("total_tokens"):
            raise AssertionError(f"unexpected completion: {body}")
        print("routing: 200")

        gw.expect(OPEN, None, 401, attempts=5)
        gw.expect(OPEN, "not-a-key", 401, attempts=5)
        gw.expect(QUOTA, open_["password"], 403, attempts=5)
        print("auth: missing/invalid key 401, other model's key 403")

        # Long generations: a stream must outlive the 60s Envoy AI Gateway default.
        # Only an error status retries (the route may still be propagating).
        slow_key = connection(SLOW)["password"]
        seconds, done = wait_for("long stream accepted", lambda: gw.stream(SLOW, slow_key))
        if seconds <= 60 or not done:
            raise AssertionError(f"{SLOW}: stream took {seconds:.0f}s, complete={done}")
        print(f"streaming: {seconds:.0f}s response completed")

        # Bring-your-own keys: consumers are independent and model-scoped.
        alpha_id = "k_e2ealphaconsumer"
        alpha_key = "oe_sk_e2e_alpha_consumer_unique_value"
        beta_key = "oe_sk_e2e_beta_consumer_unique_value"
        alpha = key_secret("e2e-alpha-key", OPEN, alpha_id, alpha_key,
                           owner_name="invoice-service")
        beta = key_secret("e2e-beta-key", OPEN, "k_e2ebetaconsumer", beta_key,
                          owner_kind="application", owner_name="analytics")
        apply_json(alpha)
        apply_json(beta)
        gw.expect(OPEN, alpha_key, 200)
        gw.expect(OPEN, beta_key, 200)
        gw.expect(QUOTA, alpha_key, 403, attempts=5)
        print("consumers: two independent keys 200, model scope 403")

        # Every key involved in an ID collision is removed; other keys survive.
        collision = key_secret("e2e-collision-key", OPEN, alpha_id,
                               "oe_sk_e2e_collision_unique_value",
                               owner_name="collision")
        apply_json(collision)
        gw.expect(OPEN, alpha_key, 401)
        gw.expect(OPEN, collision["stringData"]["api_key"], 401)
        gw.expect(OPEN, beta_key, 200, attempts=5)
        kubectl("delete", "secret/e2e-collision-key")
        gw.expect(OPEN, alpha_key, 200)
        print("collision: colliding keys 401, unrelated consumer 200")

        # Retained revocation removes only the selected consumer.
        kubectl(
            "patch", "secret/e2e-alpha-key", "--type=merge", "-p",
            '{"metadata":{"annotations":'
            '{"kserve.providers.openeverest.io/ai-gateway-key-state":"revoked"}}}',
        )
        gw.expect(OPEN, alpha_key, 401)
        gw.expect(OPEN, beta_key, 200, attempts=5)
        print("revocation: selected key 401, unrelated consumer 200")

        # Rotation overlap: old and replacement keys work until the old key expires.
        overlap_old_key = "oe_sk_e2e_overlap_old_unique_value"
        overlap_new_key = "oe_sk_e2e_overlap_new_unique_value"
        expires_at = (
            datetime.datetime.now(datetime.timezone.utc) + datetime.timedelta(seconds=90)
        ).strftime("%Y-%m-%dT%H:%M:%SZ")
        overlap_old = key_secret(
            "e2e-overlap-old-key", OPEN, "k_e2eoverlapold",
            overlap_old_key, owner_name="rotating-app", expires_at=expires_at)
        overlap_new = key_secret(
            "e2e-overlap-new-key", OPEN, "k_e2eoverlapnew",
            overlap_new_key, owner_name="rotating-app")
        apply_json(overlap_old)
        apply_json(overlap_new)
        gw.expect(OPEN, overlap_old_key, 200)
        gw.expect(OPEN, overlap_new_key, 200)
        gw.expect(OPEN, overlap_old_key, 401)
        gw.expect(OPEN, overlap_new_key, 200, attempts=5)
        print("rotation overlap: old key expires 401, replacement stays 200")

        # Rotation: deleting the key Secret mints a new key; the old one stops working.
        kubectl("delete", f"secret/{OPEN}-ai-gateway-key")
        rotated = wait_for("rotated connection Secret",
                           lambda: (c := connection(OPEN))["password"] != open_["password"] and c)
        gw.expect(OPEN, rotated["password"], 200)
        gw.expect(OPEN, open_["password"], 401)
        print("rotation: new key 200, old key 401")

        # Self-healing: the provider recreates a deleted route.
        kubectl("delete", f"aigatewayroute/{OPEN}-ai-gateway")
        wait_for("recreated AIGatewayRoute",
                 lambda: kubectl("get", f"aigatewayroute/{OPEN}-ai-gateway", "-o", "name"))
        gw.expect(OPEN, rotated["password"], 200)
        print("route recreated: 200")

        # Quota: each completion costs ~11 tokens against a 50 tokens/hour budget.
        statuses = []
        for _ in range(30):
            status, _ = gw.chat(QUOTA, quota["password"])
            if status not in (200, 429):
                time.sleep(2)
                continue
            statuses.append(status)
            if status == 429:
                break
        if statuses[0] != 200 or statuses[-1] != 429:
            raise AssertionError(f"{QUOTA} quota never enforced: {statuses}")
        gw.expect(QUOTA, quota["password"], 429, attempts=1)
        gw.expect(OPEN, rotated["password"], 200, attempts=1)
        print(f"quota: {QUOTA} {statuses}, {OPEN} unaffected")
    finally:
        gw.close()


if __name__ == "__main__":
    try:
        main()
    except Exception as exc:
        print(f"FAIL: {exc}", file=sys.stderr)
        sys.exit(1)
