# End-to-end NixOS VM test: the forge module on a real systemd host with
# Postgres, a user created with the CLI, a push and clone over HTTP, and the
# JSON API. Run it with `nix flake check`.
{ module }:
{
  name = "forge";

  nodes.server = { config, pkgs, ... }: {
    imports = [ module ];

    services.forge = {
      enable = true;
      # The VM has no route to the auth provider. The gate is exercised only
      # on requests without a cookie, which never reach it.
      publicHostname = "forge.example.test";
      authValidateURL = "https://auth.example.test/auth/validate";
      authCookies = [ "session" ];
      ssh.enable = true;
      # A key path outside dataDir, so the module must create its directory.
      # webhookKeyGenerate keeps its default (true).
      webhookKeyFile = "/var/lib/forge-keys/webhook.key";
    };

    environment.systemPackages = [
      config.services.forge.package
      pkgs.git
      pkgs.curl
      pkgs.openssh
    ];
  };

  # The same module with forge's own login and no external provider.
  nodes.standalone = { config, pkgs, ... }: {
    imports = [ module ];
    services.forge = {
      enable = true;
      authMode = "forge";
      sessionTTL = "90d";
    };
    environment.systemPackages = [ config.services.forge.package pkgs.curl ];
  };

  testScript = ''
    import json

    dsn = "postgres://forge@/forge?host=/run/postgresql&sslmode=disable"

    server.wait_for_unit("postgresql.service")
    server.wait_for_unit("forge.service")
    server.wait_for_open_port(8080)

    with subtest("create a user with the CLI and a repo over the API"):
        out = server.succeed(
            f"runuser -u forge -- env FORGE_DSN='{dsn}' forge -create-user alice"
        )
        token = out.strip().splitlines()[-1]
        server.succeed(
            f"curl -sf -X POST -H 'Authorization: Bearer {token}' "
            "-H 'Content-Type: application/json' -d '{\"name\":\"demo\"}' "
            "http://127.0.0.1:8080/api/repos"
        )

    with subtest("owner pushes, clone needs a token"):
        server.succeed(
            "mkdir -p /root/work && cd /root/work && git init -q -b main "
            "&& echo hi > hello.txt && git add hello.txt "
            "&& git -c user.name=t -c user.email=t@example.invalid commit -qm 'first commit'"
        )
        server.succeed(
            f"cd /root/work && git push -q http://alice:{token}@127.0.0.1:8080/git/demo.git main"
        )
        server.fail("GIT_TERMINAL_PROMPT=0 git clone -q http://127.0.0.1:8080/git/demo.git /root/anon-clone")
        server.succeed(f"GIT_TERMINAL_PROMPT=0 git clone -q http://alice:{token}@127.0.0.1:8080/git/demo.git /root/clone")
        server.succeed("grep -q hi /root/clone/hello.txt")

    with subtest("anonymous push is refused"):
        server.fail(
            "cd /root/work && GIT_TERMINAL_PROMPT=0 git push -q "
            "http://127.0.0.1:8080/git/demo.git main:refs/heads/anon"
        )

    with subtest("anonymous API reads are refused, token reads work"):
        server.succeed(
            "curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/api/repos | grep -q '^401$'"
        )
        server.succeed(
            f"curl -sf -H 'Authorization: Bearer {token}' http://127.0.0.1:8080/api/repos/demo/commits | grep -q 'first commit'"
        )
        server.succeed(
            f"curl -sf -H 'Authorization: Bearer {token}' 'http://127.0.0.1:8080/api/repos/demo/blob?path=hello.txt' | grep -q hi"
        )

    with subtest("web UI redirects to the login without a session cookie"):
        server.succeed(
            "curl -s -o /dev/null -w '%{http_code} %{redirect_url}' http://127.0.0.1:8080/repos/demo "
            "| grep -q '^302 https://auth.example.test/?rd=https%3A%2F%2Fforge.example.test%2Frepos%2Fdemo$'"
        )
        server.succeed("curl -s -o /dev/null -w '%{http_code}' http://127.0.0.1:8080/healthz | grep -q '^200$'")

    with subtest("git over SSH: keys come from the database, every key gets the git shell"):
        server.wait_for_unit("forge-sshd.service")
        server.wait_for_open_port(2222)
        opts = "-p 2222 -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o IdentitiesOnly=yes -o BatchMode=yes"
        api = "FORGE_URL=http://127.0.0.1:8080"

        bob_token = server.succeed(
            f"runuser -u forge -- env FORGE_DSN='{dsn}' forge -create-user bob"
        ).strip().splitlines()[-1]

        server.succeed("ssh-keygen -q -t ed25519 -N ''' -f /root/id_alice")
        server.succeed("ssh-keygen -q -t ed25519 -N ''' -f /root/id_bob")
        server.succeed("ssh-keygen -q -t ed25519 -N ''' -f /root/id_stranger")
        server.succeed(f"{api} FORGE_TOKEN={token} forge ssh-key add alice /root/id_alice.pub")
        server.succeed(f"{api} FORGE_TOKEN={bob_token} forge ssh-key add bob /root/id_bob.pub")

        alice = "GIT_SSH_COMMAND='ssh -i /root/id_alice " + opts + "'"
        bob = "GIT_SSH_COMMAND='ssh -i /root/id_bob " + opts + "'"
        stranger = "GIT_SSH_COMMAND='ssh -i /root/id_stranger " + opts + "'"
        url = "ssh://forge@127.0.0.1:2222/demo.git"

        server.succeed(f"cd /root/work && {alice} git push -q {url} main:refs/heads/over-ssh")
        server.succeed(f"{alice} git clone -q {url} /root/ssh-clone && grep -q hi /root/ssh-clone/hello.txt")

        with subtest("an unregistered key is refused"):
            server.fail(f"{stranger} git clone -q {url} /root/stranger-clone")

        with subtest("the forced command refuses shells, commands and traversal"):
            server.fail(f"ssh -i /root/id_alice {opts} forge@127.0.0.1")
            server.fail(f"ssh -i /root/id_alice {opts} forge@127.0.0.1 id")
            server.fail(f"ssh -i /root/id_alice {opts} forge@127.0.0.1 'git-upload-pack ../../etc'")
            server.fail(f"ssh -i /root/id_alice {opts} forge@127.0.0.1 'git-upload-pack /etc/passwd'")

        with subtest("private repos: owner yes, other users no; public repos readable"):
            server.succeed("echo '{\"name\":\"secret\",\"private\":true}' > /root/secret.json")
            server.succeed(
                f"curl -sf -X POST -H 'Authorization: Bearer {token}' -H 'Content-Type: application/json' "
                "-d @/root/secret.json http://127.0.0.1:8080/api/repos"
            )
            server.succeed(
                f"cd /root/work && {alice} git push -q ssh://forge@127.0.0.1:2222/secret.git main:refs/heads/main"
            )
            server.succeed(f"{alice} git clone -q ssh://forge@127.0.0.1:2222/secret.git /root/secret-clone")
            server.fail(f"{bob} git clone -q ssh://forge@127.0.0.1:2222/secret.git /root/bob-secret")
            server.succeed(f"{bob} git clone -q {url} /root/bob-demo")
            server.fail(f"cd /root/work && {bob} git push -q {url} main:refs/heads/bob")

        with subtest("removing a key cuts off access at once"):
            keys = json.loads(server.succeed(f"{api} FORGE_TOKEN={token} forge ssh-key list alice --json"))
            server.succeed(f"{api} FORGE_TOKEN={token} forge ssh-key remove alice {keys[0]['id']}")
            server.fail(f"{alice} git clone -q {url} /root/after-remove")

        with subtest("a disabled user loses access at once"):
            server.succeed(f"runuser -u forge -- env FORGE_DSN='{dsn}' forge -disable-user bob")
            server.fail(f"{bob} git clone -q {url} /root/bob-after-disable")

    with subtest("forge's own login: password, session cookie, gate"):
        standalone.wait_for_unit("forge.service")
        standalone.wait_for_open_port(8080)
        admin = f"runuser -u forge -- env FORGE_DSN='{dsn}' forge"
        base = "http://127.0.0.1:8080"
        code = "curl -s -o /dev/null -w '%{http_code}'"
        standalone.succeed(f"{admin} -create-user alice")
        password = json.loads(standalone.succeed(f"{admin} password set alice --generate --json"))["password"]

        standalone.succeed(f"curl -s -o /dev/null -w '%{{redirect_url}}' {base}/r/demo | grep -qx '{base}/login?rd=%2Fr%2Fdemo'")
        standalone.succeed(f"curl -sf {base}/login | grep -q '<div id=\"root\">'")
        # The page's own script must load before sign-in.
        script = standalone.succeed(f"curl -sf {base}/login | grep -o '/assets/[^\"]*[.]js' | head -n1").strip()
        standalone.succeed(f"curl -sf {base}{script} > /dev/null")
        standalone.succeed(f"{code} {base}/api/repos | grep -qx 401")

        def sign_in(pw):
            body = json.dumps({"user": "alice", "password": pw})
            return (
                f"-D /root/headers -X POST -H 'Origin: {base}' -H 'Content-Type: application/json' "
                f"-d '{body}' {base}/api/session"
            )
        standalone.succeed(f"{code} {sign_in('not the password')} | grep -qx 401")
        # The admin's password is temporary: it only opens the change to a new one.
        standalone.succeed(f"{code} {sign_in(password)} | grep -qx 403")
        chosen = "a password alice chose"
        standalone.succeed(f"printf '%s\\n' '{password}' '{chosen}' | FORGE_URL={base} forge password change alice")
        standalone.succeed(f"{code} {sign_in(password)} | grep -qx 401")
        standalone.succeed(f"{code} {sign_in(chosen)} | grep -qx 201")
        standalone.succeed(f"grep -qi 'max-age={90 * 24 * 3600}' /root/headers")
        cookie = standalone.succeed("grep -io 'forge_session=[0-9a-f]*' /root/headers").strip()
        standalone.succeed(f"{code} -H 'Cookie: {cookie}' {base}/api/repos | grep -qx 200")

    with subtest("webhook key: generated at first start, owner-only, never printed"):
        key_path = "/var/lib/forge-keys/webhook.key"
        server.succeed(f"test \"$(stat -c '%U:%G %a' {key_path})\" = 'forge:forge 400'")
        server.succeed(f"test \"$(base64 -d {key_path} | wc -c)\" = 32")
        key = server.succeed(f"cat {key_path}").strip()
        assert len(key) == 44, "the key file should hold one base64 line of 32 bytes"
        before = server.succeed(f"sha256sum {key_path} | cut -d' ' -f1").strip()

        # A second start must leave the existing key alone.
        server.succeed("systemctl restart forge-webhook-key.service")
        after = server.succeed(f"sha256sum {key_path} | cut -d' ' -f1").strip()
        assert before == after, "an existing webhook key was changed"

        server.succeed("journalctl -u forge-webhook-key.service -u forge.service --no-pager -o cat > /root/journal.txt")
        server.fail(f"grep -qF '{key}' /root/journal.txt")

        # forge loaded the key: webhooks can be created, and the secret is shown once.
        server.succeed(
            f"curl -sf -X POST -H 'Authorization: Bearer {token}' -H 'Content-Type: application/json' "
            "-d '{\"url\":\"https://hooks.example.test/in\",\"events\":[\"push\"]}' "
            "http://127.0.0.1:8080/api/repos/demo/webhooks | grep -q '\"secret\"'"
        )

    with subtest("embed allow-list is a database value, managed by the admin commands"):
        api = "FORGE_URL=http://127.0.0.1:8080"
        admin = f"runuser -u forge -- env FORGE_DSN='{dsn}' forge"

        assert json.loads(server.succeed(f"{admin} -embed-origin-list --json")) == []
        # Embeds are off until an origin is on the list.
        server.fail(f"{api} FORGE_TOKEN={token} forge embed add demo --title CI --url https://runner.example.test/runs")

        added = json.loads(server.succeed(f"{admin} -embed-origin-add https://runner.example.test --json"))
        assert added["origin"] == "https://runner.example.test", added
        server.fail(f"{admin} -embed-origin-add https://runner.example.test")
        server.succeed(f"{api} FORGE_TOKEN={token} forge embed add demo --title CI --url https://runner.example.test/runs")
        server.fail(f"{api} FORGE_TOKEN={token} forge embed add demo --title x --url https://evil.example.test/")

        server.succeed(f"{admin} -embed-origin-remove https://runner.example.test")
        assert json.loads(server.succeed(f"{admin} -embed-origin-list --json")) == []
        server.fail(f"{api} FORGE_TOKEN={token} forge embed add demo --title CI --url https://runner.example.test/runs")
  '';
}
