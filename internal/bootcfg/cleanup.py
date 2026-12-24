# Runs once at the end of first boot: removes the Wi-Fi password and the
# password hash from the boot partition, which anyone holding the card can read.
import json, os, re, yaml

root = os.environ.get("CLEANUP_ROOT", "")
network = root + "/boot/firmware/network-config"
user = root + "/boot/firmware/user-data"


def load(path):
    with open(path, encoding="utf-8") as f:
        return yaml.safe_load(f) or {}


secrets = [u["passwd"] for u in load(user).get("users", []) if u.get("passwd")]
for card in load(network).get("network", {}).get("wifis", {}).values():
    for ap in card.get("access-points", {}).values():
        if ap.get("password"):
            secrets.append(ap["password"])

for name in ("cloud-init.log", "cloud-init-output.log"):
    try:
        f = open(root + "/var/log/" + name, "r+b")
    except FileNotFoundError:
        continue
    with f:  # rewritten in place, cloud-init still has it open
        data = f.read()
        for s in secrets:
            forms = {s, repr(s)[1:-1], json.dumps(s)[1:-1], json.dumps(s, ensure_ascii=False)[1:-1]}
            for form in sorted(forms, key=len, reverse=True):
                data = data.replace(form.encode(), b"<removed>")
        f.seek(0)
        f.write(data)
        f.truncate()

with open(user, encoding="utf-8") as f:
    kept = re.sub(r"(?m)^\s+passwd: .*\n", "", f.read())
with open(user, "w", encoding="utf-8") as f:
    f.write(kept)
with open(network, "w", encoding="utf-8") as f:
    f.write("# Applied on first boot, then removed because it held the Wi-Fi password.\n")
