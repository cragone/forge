{ config, lib, pkgs, ... }:

let
  cfg = config.services.forge;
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
        Listen address. Loopback by default: public access is expected through
        a reverse proxy or the Cloudflare Tunnel, so no port is opened here.
      '';
    };

    dataDir = lib.mkOption {
      type = lib.types.path;
      default = "/var/lib/forge";
      description = "Holds the bare git repositories under repos/.";
    };
  };

  config = lib.mkIf cfg.enable {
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
    ];

    systemd.services.forge = {
      description = "forge git server";
      wantedBy = [ "multi-user.target" ];
      after = [ "network-online.target" "postgresql.service" ];
      wants = [ "network-online.target" ];
      requires = [ "postgresql.service" ];

      # git is shelled out to for repo creation and browsing.
      path = [ pkgs.git ];

      environment = {
        FORGE_DSN = "postgres://forge@/forge?host=/run/postgresql&sslmode=disable";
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
  };
}
