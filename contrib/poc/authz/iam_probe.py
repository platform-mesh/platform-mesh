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

"""Exercise the IAM HTTP route with the ordinary owner from the Tilt Dex fixture."""

import json
from pathlib import Path
import ssl
import sys
import time
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def probe(action, workspace, user, role):
    domain = "pm.127-0-0-1.sslip.io:31000"
    ca = Path(__file__).resolve().parents[2] / "tilt/.secret/ca.crt"
    tls = ssl.create_default_context(cafile=str(ca))
    # urllib leaves ALPN unset when given a custom TLS context.
    tls.set_alpn_protocols(["http/1.1"])
    owner = "dev@portal.localhost"
    token_request = urlencode({
        "grant_type": "password", "client_id": "platform-mesh",
        "client_secret": "local-dev-platform-mesh-secret", "username": owner,
        "password": "password", "scope": "openid email profile groups",
    }).encode()
    with urlopen(f"https://{domain}/dex/token", data=token_request, context=tls, timeout=30) as response:
        token = json.load(response)["id_token"]

    parent, account = workspace.rsplit(":", 1)
    org = workspace.split(":")[2]

    def graphql(query, variables):
        data = json.dumps({"query": query, "variables": variables}).encode()
        req = Request(f"https://{org}.{domain}/iam/graphql", data=data, headers={
            "Authorization": "Bearer " + token, "Content-Type": "application/json",
        })
        with urlopen(req, context=tls, timeout=30) as response:
            result = json.load(response)
        if result.get("errors"):
            raise RuntimeError(result["errors"])
        return result["data"]

    variables = {"ctx": {"group": "core.platform-mesh.io", "kind": "Account",
                         "accountPath": parent, "resource": {"name": account}}}
    if action == "iam-assign":
        variables["change"] = {"userId": user, "roles": [role]}
        result = graphql("""
            mutation($ctx:ResourceContext!,$change:UserRoleChange!) {
              assignRolesToUsers(context:$ctx,changes:[$change]) { success errors assignedCount }
            }""", variables)["assignRolesToUsers"]
        if not result["success"] or result["assignedCount"] != 1:
            raise RuntimeError(f"Assignment did not create an assignment: {result}")
    else:
        variables["input"] = {"userId": user, "role": role}
        result = graphql("""
            mutation($ctx:ResourceContext!,$input:RemoveRoleInput!) {
              removeRole(context:$ctx,input:$input) { success error wasAssigned }
            }""", variables)["removeRole"]
        if not result["success"] or not result["wasAssigned"]:
            raise RuntimeError(f"Removal did not revoke an assignment: {result}")

    # The provider's informer can lag the mutation response.
    for _ in range(30):
        result = graphql("{knownUsers(page:{limit:100}) {users {user {email}}}}", {})
        emails = {row["user"]["email"] for row in result["knownUsers"]["users"]}
        if owner in emails and (user in emails) == (action == "iam-assign"):
            return
        time.sleep(1)
    raise RuntimeError("IAM knownUsers did not reflect the assignment mutation")


if __name__ == "__main__":
    probe(*sys.argv[1:])
