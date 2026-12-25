const VERSION = "0.6.39";

const POSIX_MANIFEST_SIGNER_PUB = `-----BEGIN PUBLIC KEY-----
MFkwEwYHKoZIzj0CAQYIKoZIzj0DAQcDQgAEP76iPsuy+mxxZQ/D2/XOaJEqYK1H
+X5rLDmnNphgWRUpBWc68p3lMyDc0YWRc6ueNMKxPro+vhSAG1BeRTQysA==
-----END PUBLIC KEY-----
`;

export default {
  schema: 1,
  app: "rustright",
  version: VERSION,
  // The @rightkit/release that CI installs for a release, once for all its jobs (P098, 26 December 2026).
  rightkitRelease: "0.6.104",
  directRelease: {
    product: "rustright",
    repository: "bogusyogi/rustright",
    minimumBootstrapVersion: "0.6.2",
    bootstrapVersion: "0.6.2",
    outputDir: "dist/direct-release",
    assets: [
      {
        target: "macos-arm64",
        name: `rustright-${VERSION}-macos-arm64.tar.gz`,
        archive: `dist/archives/rustright-${VERSION}-macos-arm64.tar.gz`,
        sourceDir: "dist/native/macos-arm64",
        executablePath: "bin/gate",
        nativeSignaturePolicy: "developer-id-notarized",
      },
      {
        target: "macos-x86_64",
        name: `rustright-${VERSION}-macos-x86_64.tar.gz`,
        archive: `dist/archives/rustright-${VERSION}-macos-x86_64.tar.gz`,
        sourceDir: "dist/native/macos-x86_64",
        executablePath: "bin/gate",
        nativeSignaturePolicy: "developer-id-notarized",
      },
      {
        target: "linux-x86_64",
        name: `rustright-${VERSION}-linux-x86_64.tar.gz`,
        archive: `dist/archives/rustright-${VERSION}-linux-x86_64.tar.gz`,
        sourceDir: "dist/native/linux-x86_64",
        executablePath: "bin/gate",
        nativeSignaturePolicy: "manifest-sha256-only",
      },
      {
        target: "linux-arm64",
        name: `rustright-${VERSION}-linux-arm64.tar.gz`,
        archive: `dist/archives/rustright-${VERSION}-linux-arm64.tar.gz`,
        sourceDir: "dist/native/linux-arm64",
        executablePath: "bin/gate",
        nativeSignaturePolicy: "manifest-sha256-only",
      },
      {
        target: "windows-x86_64",
        name: `rustright-${VERSION}-windows-x86_64.zip`,
        archive: `dist/archives/rustright-${VERSION}-windows-x86_64.zip`,
        sourceDir: "dist/native/windows-x86_64",
        executablePath: "bin/gate.exe",
        nativeSignaturePolicy: "authenticode-valid",
      },
    ],
    bootstrap: {
      installRootSubdir: "RustRight/release",
      posixInstallRootSubdir: "RustRight/release",
      executablePath: "bin/gate.exe",
      posixExecutablePath: "bin/gate",
      macosTeamId: "6KLGD3LLKF",
      acceptedPosixManifestSigners: [
        {
          id: "rustright-posix-ecdsa-v1",
          publicKeyPem: POSIX_MANIFEST_SIGNER_PUB,
        },
      ],
      activationArgs: ["version", "--install-bin"],
      postSwapArgs: ["version", "--install-bin"],
      windowsSwitchWaitSeconds: 3600, // a build begun during the download failed two installs on the Dell (23 December 2026)
      statusArgs: ["version", "--json"],
      expectedStatusKind: "gate-version",
      expectedStatus: "complete",
      generatePosixBootstrap: true,
    },
  },
};
