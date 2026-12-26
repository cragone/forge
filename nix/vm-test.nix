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
    };

    environment.systemPackages = [
      config.services.forge.package
      pkgs.git
      pkgs.curl
    ];
  };

  testScript = ''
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
  '';
}
