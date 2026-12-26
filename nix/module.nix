{ config, lib, pkgs, ... }:

let
  cfg = config.services.forge;

  forgeDsn = "postgres://forge@/forge?host=/run/postgresql&sslmode=disable";

  # The two commands sshd runs (see ssh_git.go). The DSN is the same peer-auth
  # socket the service uses, so there is no secret. Arguments come from sshd
  # and are passed through "$@", never interpreted.
  sshGitShell = pkgs.writeShellScript "forge-git-shell" ''
    export FORGE_DSN=${lib.escapeShellArg forgeDsn}
    export PATH=${lib.makeBinPath [ pkgs.git ]}
    exec ${cfg.package}/bin/forge ssh-git-shell --data ${lib.escapeShellArg "${cfg.dataDir}/repos"} "$@"
  '';

  sshAuthorizedKeys = pkgs.writeShellScript "forge-ssh-keys" ''
    export FORGE_DSN=${lib.escapeShellArg forgeDsn}
    exec ${cfg.package}/bin/forge ssh-authorized-keys --login forge --shell ${sshGitShell} "$@"
  '';

  sshdConfig = pkgs.writeText "forge-sshd_config" ''
    Port ${toString cfg.ssh.port}
    ListenAddress ${cfg.ssh.listenAddress}
    HostKey /var/lib/forge-ssh/ssh_host_ed25519_key
    PidFile /run/forge-sshd.pid
    LogLevel INFO

    # Keys come only from forge's database, never from ~/.ssh.
    AuthorizedKeysFile none
    AuthorizedKeysCommand /etc/ssh/forge-ssh-keys %u %t %k
    AuthorizedKeysCommandUser forge
    AllowUsers forge

    PubkeyAuthentication yes
    PasswordAuthentication no
    KbdInteractiveAuthentication no
    PermitRootLogin no
    PermitEmptyPasswords no
    UsePAM yes
    # The commands live in /nix/store, which sshd rejects under StrictModes
    # (group-writable directory). No ~/.ssh files are read, so nothing else
    # depends on StrictModes.
    StrictModes no
    PermitTTY no
    X11Forwarding no
    AllowTcpForwarding no
    AllowAgentForwarding no
    PermitTunnel no
    PermitUserEnvironment no
    AcceptEnv GIT_PROTOCOL
  '';

  backupScript = pkgs.writeShellApplication {
    name = "forge-backup";
    runtimeInputs = [
      config.services.postgresql.package
      pkgs.gnutar
      pkgs.gzip
      pkgs.coreutils
      pkgs.findutils
    ];
    text = ''
      dir=${lib.escapeShellArg (toString cfg.backup.directory)}
      keep=${toString cfg.backup.keep}
      stamp=$(date -u +%Y%m%dT%H%M%SZ)
      work="$dir/$stamp.partial"

      # Remove the partial set on any exit. After the final mv it is a no-op.
      trap 'rm -rf "$work"' EXIT
      mkdir -p "$work"

      # Peer auth over the unix socket: this runs as the forge user, which is
      # also the forge database role, so no password is needed.
      pg_dump -h /run/postgresql -U forge -Fc -f "$work/database.dump" forge
      tar -C ${lib.escapeShellArg (toString cfg.dataDir)} -czf "$work/repos.tar.gz" repos

      mv "$work" "$dir/$stamp"

      # Keep the newest $keep sets. Names sort by time (UTC timestamp).
      find "$dir" -mindepth 1 -maxdepth 1 -type d -name '[0-9]*T*Z' \
        | sort | head -n "-$keep" | xargs -r rm -rf --
    '';
  };
in
{
  options.services.forge = {
    enable = lib.mkEnableOption "forge, a self-hosted git server";

    package = lib.mkOption {
      type = lib.types.package;
      default = pkgs.callPackage ./package.nix { };
      defaultText = lib.literalExpression "pkgs.callPackage ./package.nix { }";
      description = "The forge package to run.";
    };

    addr = lib.mkOption {
      type = lib.types.str;
      default = "127.0.0.1:8080";
      description = ''
        Listen address. Loopback by default: public access goes through the
        Super Matrix relay on this host, so no port is opened here.
      '';
    };

    dataDir = lib.mkOption {
      type = lib.types.path;
      default = "/var/lib/forge";
      description = "Holds the bare git repositories under repos/.";
    };

    backup = {
      enable = lib.mkEnableOption "nightly backups of the forge database and repositories";

      directory = lib.mkOption {
        type = lib.types.path;
        default = "/var/backup/forge";
        description = ''
          Target directory for backups. Each run writes one timestamped
          directory containing database.dump (pg_dump custom format) and
          repos.tar.gz. Owned by the forge user.
        '';
      };

      calendar = lib.mkOption {
        type = lib.types.str;
        default = "*-*-* 03:00:00";
        description = "systemd OnCalendar expression for when the backup runs.";
      };

      keep = lib.mkOption {
        type = lib.types.ints.positive;
        default = 14;
        description = "Number of backup sets to keep. Older sets are deleted after each run.";
      };
    };

    publicHostname = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "git.example.com";
      description = ''
        Public hostname that users reach forge at. It is served through the
        Super Matrix relay (see the README). Exported to the server as
        FORGE_PUBLIC_HOSTNAME for links, clone URLs and login redirects. Null
        leaves it unset. Required when authValidateURL is set.
      '';
    };

    authValidateURL = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://auth.example.com/auth/validate";
      description = ''
        Forward-auth endpoint that puts all of forge behind a login. Works with
        any provider that answers 200 for a valid session and 401 otherwise.
        forge sends only the cookies named in authCookies. 200 lets the request
        through. 401 sends a browser to authLoginURL with rd set to the
        requested page. Any other answer, or no answer, returns 503.

        Every path except /healthz is gated. Programs (the CLI, git) pass with a
        valid forge token instead of a login session. Anonymous git clone and
        anonymous API reads are not possible while this is set.

        Null disables the gate. Use null only for local testing, because forge
        is then open to anyone who can reach it.
      '';
    };

    authCookies = lib.mkOption {
      type = lib.types.listOf lib.types.str;
      default = [ ];
      example = [ "session" ];
      description = "Names of the session cookies sent to authValidateURL. Required when authValidateURL is set.";
    };

    ssh = {
      enable = lib.mkEnableOption "git over SSH, served by a separate sshd that runs forge's git shell";

      listenAddress = lib.mkOption {
        type = lib.types.str;
        default = "127.0.0.1";
        description = ''
          Address forge's sshd listens on. Loopback by default, like addr.
          Use an address clients can reach to allow SSH from other machines.
        '';
      };

      port = lib.mkOption {
        type = lib.types.port;
        default = 2222;
        description = ''
          Port of forge's sshd. It is separate from the host's own sshd, so
          the host's administrative SSH is not changed. Clients connect as
          the forge user: ssh://forge@HOST:PORT/REPO.git
        '';
      };

      openFirewall = lib.mkOption {
        type = lib.types.bool;
        default = false;
        description = "Open ssh.port in the host firewall.";
      };
    };

    authLoginURL = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://auth.example.com/";
      description = "Login page for browsers. Null uses the root of authValidateURL's origin.";
    };

    authIdentityHeader = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "X-Auth-User-Id";
      description = "Response header of authValidateURL that carries the provider's stable user id. Browser sign-in needs it, and the id must then be linked with `forge identity link`. Null reads no identity, so browsers cannot open a session.";
    };
  };

  config = lib.mkIf cfg.enable {
    assertions = [
      {
        assertion =
          cfg.publicHostname == null
          || builtins.match "[a-z0-9]([a-z0-9-]*[a-z0-9])?(\\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)*" cfg.publicHostname != null;
        message = "services.forge.publicHostname must be a bare DNS hostname (lowercase letters, digits, hyphens, dots), without a scheme or port.";
      }
      {
        assertion = cfg.authValidateURL == null || cfg.publicHostname != null;
        message = "services.forge.publicHostname must be set when services.forge.authValidateURL is set, so login redirects name the public host.";
      }
      {
        assertion = cfg.authValidateURL == null || cfg.authCookies != [ ];
        message = "services.forge.authCookies must name at least one cookie when services.forge.authValidateURL is set.";
      }
    ];

    # Postgres runs on this host. The forge role authenticates over the local
    # unix socket by peer auth, so there is no password to store or leak.
    services.postgresql = {
      enable = true;
      ensureDatabases = [ "forge" ];
      ensureUsers = [
        {
          name = "forge";
          ensureDBOwnership = true;
        }
      ];
    };

    users.users.forge = {
      isSystemUser = true;
      group = "forge";
      home = cfg.dataDir;
      description = "forge git server";
    };
    users.groups.forge = { };

    # forge's sshd runs the forced command as the forge user, and sshd needs
    # a shell to run it. Keys only ever get the forced command, no pty.
    users.users.forge.shell = lib.mkIf cfg.ssh.enable "${pkgs.bashInteractive}/bin/bash";

    # OpenSSH's privilege separation user. The host's own sshd module defines
    # it too, so it is only defined here when that module is off.
    users.users.sshd = lib.mkIf (cfg.ssh.enable && !config.services.openssh.enable) {
      isSystemUser = true;
      group = "sshd";
      description = "SSH privilege separation user";
    };
    users.groups.sshd = lib.mkIf (cfg.ssh.enable && !config.services.openssh.enable) { };

    # The forge user's password is locked, which OpenSSH refuses unless PAM
    # decides the account. This PAM service makes sshd use PAM for accounts.
    security.pam.services.sshd = lib.mkIf cfg.ssh.enable { };

    networking.firewall.allowedTCPPorts = lib.mkIf (cfg.ssh.enable && cfg.ssh.openFirewall) [ cfg.ssh.port ];

    # sshd refuses an AuthorizedKeysCommand whose path runs through a
    # directory that is not root-owned and private, and /nix/store is not.
    # A symlink does not help (sshd resolves it), so this is a root-owned
    # copy of the wrapper under /etc/ssh. The wrapper itself runs from the
    # store.
    environment.etc."ssh/forge-ssh-keys" = lib.mkIf cfg.ssh.enable {
      source = sshAuthorizedKeys;
      mode = "0755";
    };

    systemd.tmpfiles.rules = [
      "d ${cfg.dataDir} 0750 forge forge -"
      "d ${cfg.dataDir}/repos 0750 forge forge -"
    ] ++ lib.optional cfg.backup.enable
      "d ${cfg.backup.directory} 0750 forge forge -";

    systemd.services.forge = {
      description = "forge git server";
      wantedBy = [ "multi-user.target" ];
      # postgresql-setup creates the forge role and database, so start after it.
      after = [ "network-online.target" "postgresql.service" "postgresql-setup.service" ];
      wants = [ "network-online.target" ];
      requires = [ "postgresql.service" ];

      # git is shelled out to for repo creation and browsing.
      path = [ pkgs.git ];

      environment = {
        FORGE_DSN = forgeDsn;
      } // lib.optionalAttrs (cfg.publicHostname != null) {
        FORGE_PUBLIC_HOSTNAME = cfg.publicHostname;
      } // lib.optionalAttrs (cfg.authValidateURL != null) {
        FORGE_AUTH_VALIDATE_URL = cfg.authValidateURL;
        FORGE_AUTH_COOKIES = lib.concatStringsSep " " cfg.authCookies;
      } // lib.optionalAttrs (cfg.authLoginURL != null) {
        FORGE_AUTH_LOGIN_URL = cfg.authLoginURL;
      } // lib.optionalAttrs (cfg.authIdentityHeader != null) {
        FORGE_AUTH_IDENTITY_HEADER = cfg.authIdentityHeader;
      };

      serviceConfig = {
        User = "forge";
        Group = "forge";
        ExecStart = "${cfg.package}/bin/forge -addr ${cfg.addr} -data ${cfg.dataDir}/repos";
        WorkingDirectory = cfg.dataDir;
        Restart = "on-failure";
        RestartSec = "5s";

        # Hardening: the service only writes under dataDir.
        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        ReadWritePaths = [ cfg.dataDir ];
      };
    };

    # forge's own sshd, separate from the host's. It keeps its host key in its
    # state directory. Keys come only from forge's database (AuthorizedKeysCommand),
    # and every key gets the forced git shell.
    systemd.services.forge-sshd = lib.mkIf cfg.ssh.enable {
      description = "forge git over SSH (sshd)";
      wantedBy = [ "multi-user.target" ];
      after = [ "network.target" "forge.service" ];

      serviceConfig = {
        ExecStartPre = pkgs.writeShellScript "forge-sshd-prepare" ''
          set -eu
          key=/var/lib/forge-ssh/ssh_host_ed25519_key
          if [ ! -s "$key" ]; then
            ${pkgs.openssh}/bin/ssh-keygen -q -t ed25519 -N "" -f "$key"
          fi
          ${pkgs.openssh}/bin/sshd -t -f ${sshdConfig}
        '';
        ExecStart = "${pkgs.openssh}/bin/sshd -D -e -f ${sshdConfig}";
        StateDirectory = "forge-ssh";
        StateDirectoryMode = "0700";
        KillMode = "process";
        Restart = "on-failure";
        RestartSec = "5s";
      };
    };

    systemd.services.forge-backup = lib.mkIf cfg.backup.enable {
      description = "forge backup (database and repositories)";
      after = [ "postgresql.service" ];
      requires = [ "postgresql.service" ];

      serviceConfig = {
        Type = "oneshot";
        User = "forge";
        Group = "forge";
        ExecStart = "${backupScript}/bin/forge-backup";

        NoNewPrivileges = true;
        ProtectSystem = "strict";
        ProtectHome = true;
        PrivateTmp = true;
        ReadOnlyPaths = [ cfg.dataDir ];
        ReadWritePaths = [ cfg.backup.directory ];
      };
    };

    systemd.timers.forge-backup = lib.mkIf cfg.backup.enable {
      description = "nightly forge backup";
      wantedBy = [ "timers.target" ];
      timerConfig = {
        OnCalendar = cfg.backup.calendar;
        Persistent = true;
      };
    };
  };
}
