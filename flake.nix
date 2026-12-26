{
  description = "forge: self-hosted git server";

  inputs.nixpkgs.url = "github:NixOS/nixpkgs/nixos-unstable";

  outputs = { self, nixpkgs }:
    let
      systems = [ "x86_64-linux" "aarch64-linux" ];
      forAllSystems = f: nixpkgs.lib.genAttrs systems (system: f nixpkgs.legacyPackages.${system});
    in
    {
      packages = forAllSystems (pkgs: {
        default = pkgs.callPackage ./nix/package.nix { };
        forge = pkgs.callPackage ./nix/package.nix { };
      });

      checks = forAllSystems (pkgs: {
        vm = pkgs.testers.nixosTest (import ./nix/vm-test.nix { module = self.nixosModules.default; });
      });

      nixosModules.default = import ./nix/module.nix;
      nixosModules.forge = import ./nix/module.nix;
    };
}
