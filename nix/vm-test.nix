# End-to-end NixOS VM test: the forge module on a real systemd host with
# Postgres, a user created with the CLI, a push and clone over HTTP, and the
# JSON API. Run it with `nix flake check`.
{ module }:
{
  name = "forge";

  nodes.server = { config, pkgs, ... }: {
    imports = [ module ];

    services.forge.enable = true;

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

    with subtest("owner pushes, anonymous clone works"):
        server.succeed(
            "mkdir -p /root/work && cd /root/work && git init -q -b main "
            "&& echo hi > hello.txt && git add hello.txt "
            "&& git -c user.name=t -c user.email=t@example.invalid commit -qm 'first commit'"
        )
        server.succeed(
            f"cd /root/work && git push -q http://alice:{token}@127.0.0.1:8080/git/demo.git main"
        )
        server.succeed("GIT_TERMINAL_PROMPT=0 git clone -q http://127.0.0.1:8080/git/demo.git /root/clone")
        server.succeed("grep -q hi /root/clone/hello.txt")

    with subtest("anonymous push is refused"):
        server.fail(
            "cd /root/work && GIT_TERMINAL_PROMPT=0 git push -q "
            "http://127.0.0.1:8080/git/demo.git main:refs/heads/anon"
        )

    with subtest("API reads the pushed commit"):
        server.succeed(
            "curl -sf http://127.0.0.1:8080/api/repos/demo/commits | grep -q 'first commit'"
        )
        server.succeed(
            "curl -sf 'http://127.0.0.1:8080/api/repos/demo/blob?path=hello.txt' | grep -q hi"
        )
  '';
}
