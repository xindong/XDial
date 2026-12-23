package com.xd.xdial.android;

import java.io.File;
import java.io.IOException;
import java.net.URL;
import java.nio.file.Files;
import java.util.Arrays;
import java.util.zip.ZipEntry;
import java.util.zip.ZipOutputStream;

import org.junit.Test;

public final class UpdateArchiveTest {
    private static final byte[] PAYLOAD = {0, 1, 2, 3};
    private static final String HASH = UpdateArchive.hex(UpdateArchive.digest().digest(PAYLOAD));

    private interface Action { void run() throws IOException; }

    private static void rejects(Action action) throws IOException {
        try {
            action.run();
            throw new AssertionError("Unsafe update accepted");
        } catch (IOException expected) { }
    }

    private static void fixture(File file, String... entries) throws IOException {
        try (ZipOutputStream zip = new ZipOutputStream(Files.newOutputStream(file.toPath()))) {
            for (String name : entries) {
                zip.putNextEntry(new ZipEntry(name));
                zip.write(PAYLOAD);
                zip.closeEntry();
            }
        }
    }

    @Test
    public void validatesDownloadOriginAndArchiveContents() throws IOException {
        URL base = new URL("https://example.invalid/s/demo/android/");
        String prefix = "https://example.invalid/s/demo/downloads/";
        String address = prefix + "app-arm64.apk.zip";
        if (!UpdateArchive.downloadURL(base, address, 42).toString().equals(address + "?v=42")) {
            throw new AssertionError("Unexpected download URL");
        }
        for (String bad : new String[]{address.replace("https:", "http:"), address.replace("demo", "other"),
                address.replace("example.invalid", "other.invalid"), address.replace("/s/", ":8443/s/"),
                prefix + "../x.apk.zip", prefix + "%2fapp.apk.zip", address + "#x", address + "?a=b"}) {
            rejects(() -> UpdateArchive.downloadURL(base, bad, 42));
        }
        File zip = File.createTempFile("update-", ".zip");
        File apk = File.createTempFile("update-", ".apk");
        try {
            fixture(zip, "app.apk", "SHA256SUMS.txt");
            UpdateArchive.extract(zip, apk, HASH);
            if (!Arrays.equals(PAYLOAD, Files.readAllBytes(apk.toPath()))) throw new AssertionError();
            rejects(() -> UpdateArchive.extract(zip, apk, "0".repeat(64)));
            for (String[] bad : new String[][]{{}, {"SHA256SUMS.txt"}, {"../app.apk"}, {"sub/app.apk"},
                    {"a.apk", "b.apk"}, {"a.apk", "other.txt"}, {"a.apk", "b.apk", "c.apk"}}) {
                fixture(zip, bad);
                rejects(() -> UpdateArchive.extract(zip, apk, HASH));
            }
        } finally {
            zip.delete();
            apk.delete();
        }
    }
}
