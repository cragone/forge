{ lib, buildGoModule, buildNpmPackage, git }:

let
  # The React UI, built from the committed lockfile. Its dist/ is embedded in
  # the Go binary by ui.go.
  web = buildNpmPackage {
    pname = "forge-web";
    version = "0.1.0";

    src = lib.cleanSourceWith {
      src = ../web;
      filter = path: _type: !(lib.hasSuffix "/dist" path);
    };

    npmDepsHash = "sha256-rT2Ndp0qWJCBiGgvNqQKGDjP/CicXqi5uRH5RmYUK30=";

    installPhase = ''
      runHook preInstall
      cp -r dist $out
      runHook postInstall
    '';
  };
in
buildGoModule {
  pname = "forge";
  version = "0.1.0";

  src = lib.cleanSource ../.;

  vendorHash = "sha256-dJ1c9c2o9fo+DiKZHiREtAPjHBl930FL8td4ByLqSRI=";

  # Put the built UI where ui.go embeds it.
  preBuild = ''
    rm -rf web/dist
    cp -r ${web} web/dist
    chmod -R u+w web/dist
  '';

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
