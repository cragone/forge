{ config, lib, pkgs, ... }:

let
  cfg = config.services.forge;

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

    authLoginURL = lib.mkOption {
      type = lib.types.nullOr lib.types.str;
      default = null;
      example = "https://auth.example.com/";
      description = "Login page for browsers. Null uses the root of authValidateURL's origin.";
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
        FORGE_DSN = "postgres://forge@/forge?host=/run/postgresql&sslmode=disable";
      } // lib.optionalAttrs (cfg.publicHostname != null) {
        FORGE_PUBLIC_HOSTNAME = cfg.publicHostname;
      } // lib.optionalAttrs (cfg.authValidateURL != null) {
        FORGE_AUTH_VALIDATE_URL = cfg.authValidateURL;
        FORGE_AUTH_COOKIES = lib.concatStringsSep " " cfg.authCookies;
      } // lib.optionalAttrs (cfg.authLoginURL != null) {
        FORGE_AUTH_LOGIN_URL = cfg.authLoginURL;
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
