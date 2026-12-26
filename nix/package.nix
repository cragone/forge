{ lib, buildGoModule, git }:

buildGoModule {
  pname = "forge";
  version = "0.1.0";

  src = lib.cleanSource ../.;

  vendorHash = "sha256-wlkpW4+YosYVBynxE/zYSbNfk0J+hW74LqD7fm+uAL8=";

  # No cgo: the database driver is pure Go (pgx via gorm's postgres driver).
  env.CGO_ENABLED = "0";

  # Tests and the server shell out to git.
  nativeCheckInputs = [ git ];

  ldflags = [ "-s" "-w" ];

  meta = {
    description = "Self-hosted git server with a JSON API";
    mainProgram = "forge";
    license = lib.licenses.mit;
  };
}
