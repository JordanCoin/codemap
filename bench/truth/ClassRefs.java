// Kotlin and Scala truth: what the compiled classes of a release refer to.
//
//   java bench/truth/ClassRefs.java <repo-root at the release's tag> <out.edges> <jar>...
//
// The jars are the ones the project published, so the edges are what its own
// compiler resolved, and nothing is built here. A class maps to a source file by
// its package and SourceFile attribute; one that fits two files is left out. An
// edge means a class of the source file refers to a class of the target: a type
// it uses, or the owner of a member it calls or a field it declares. Imports the
// compiler dropped (unused, or only an inlined constant) are not in it, so
// precision against it is a lower bound.
import java.io.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.*;
import java.util.*;
import java.util.regex.*;
import java.util.zip.*;

public class ClassRefs {
    record Parsed(String name, String source, Set<String> refs) {}

    static final Pattern PACKAGE = Pattern.compile("(?m)^\\s*package\\s+(?!object\\b)([\\w.`]+)");
    static final Pattern TYPE = Pattern.compile("L([^;<]+)[;<]");

    static Parsed parse(byte[] bytes) throws IOException {
        DataInputStream in = new DataInputStream(new ByteArrayInputStream(bytes));
        in.readInt(); in.readInt();
        int count = in.readUnsignedShort();
        String[] text = new String[count];
        int[] classes = new int[count];
        for (int i = 1; i < count; i++) {
            switch (in.readUnsignedByte()) {
                case 1 -> text[i] = in.readUTF();
                case 3, 4, 9, 10, 11, 12, 17, 18 -> in.readInt();
                case 5, 6 -> { in.readLong(); i++; }
                case 7 -> classes[i] = in.readUnsignedShort();
                case 8, 16, 19, 20 -> in.readUnsignedShort();
                case 15 -> { in.readByte(); in.readShort(); }
                default -> throw new IOException("constant pool");
            }
        }
        Set<String> refs = new HashSet<>();
        for (int c : classes) if (c != 0) {
            if (text[c].startsWith("[")) types(text[c], refs); else refs.add(text[c]);
        }
        in.readUnsignedShort();
        String name = text[classes[in.readUnsignedShort()]];
        in.readUnsignedShort();
        for (int n = in.readUnsignedShort(); n > 0; n--) in.readUnsignedShort();
        for (int kind = 0; kind < 2; kind++)
            for (int n = in.readUnsignedShort(); n > 0; n--) {
                in.readUnsignedShort(); in.readUnsignedShort();
                types(text[in.readUnsignedShort()], refs);
                for (int a = in.readUnsignedShort(); a > 0; a--) { in.readUnsignedShort(); in.skipNBytes(in.readInt()); }
            }
        String source = null;
        for (int a = in.readUnsignedShort(); a > 0; a--) {
            String attribute = text[in.readUnsignedShort()];
            int size = in.readInt();
            if (attribute.equals("SourceFile")) source = text[in.readUnsignedShort()]; else in.skipNBytes(size);
        }
        return new Parsed(name, source, refs);
    }

    static void types(String descriptor, Set<String> refs) {
        for (Matcher m = TYPE.matcher(descriptor); m.find(); ) refs.add(m.group(1));
    }

    public static void main(String[] args) throws Exception {
        Path root = Path.of(args[0]);
        Process git = new ProcessBuilder("git", "-C", root.toString(), "ls-files", "-z", "*.kt", "*.scala", "*.java").start();
        Map<String, List<String>> sources = new HashMap<>(); // package + file name -> files
        for (String f : new String(git.getInputStream().readAllBytes(), StandardCharsets.UTF_8).split("\0")) {
            if (f.isEmpty() || !Files.isRegularFile(root.resolve(f))) continue;
            List<String> parts = new ArrayList<>();
            Matcher m = PACKAGE.matcher(Files.readString(root.resolve(f), StandardCharsets.ISO_8859_1).replaceAll("(?s)/\\*.*?\\*/", ""));
            while (m.find()) { parts.add(m.group(1).replace("`", "")); if (!f.endsWith(".scala")) break; }
            sources.computeIfAbsent(String.join("/", parts).replace('.', '/') + "|" + Path.of(f).getFileName(), k -> new ArrayList<>()).add(f);
        }
        List<Parsed> classes = new ArrayList<>();
        for (String jar : Arrays.copyOfRange(args, 2, args.length))
            try (ZipFile zip = new ZipFile(jar)) {
                for (var e : Collections.list(zip.entries()))
                    if (e.getName().endsWith(".class") && !e.getName().startsWith("META-INF")) classes.add(parse(zip.getInputStream(e).readAllBytes()));
            }
        Map<String, String> fileOf = new HashMap<>();
        int lost = 0;
        for (Parsed c : classes) {
            String pkg = c.name.contains("/") ? c.name.substring(0, c.name.lastIndexOf('/')) : "";
            List<String> files = sources.get(pkg + "|" + c.source);
            // A Scala package object's classes sit one package deeper than its file says.
            if (files == null && pkg.contains("/")) files = sources.get(pkg.substring(0, pkg.lastIndexOf('/')) + "|" + c.source);
            if (files == null || files.size() != 1) lost++; else fileOf.put(c.name, files.get(0));
        }
        Set<String> edges = new TreeSet<>();
        for (Parsed c : classes) {
            String from = fileOf.get(c.name);
            if (from == null) continue;
            for (String ref : c.refs) {
                String to = fileOf.get(ref);
                if (to != null && !to.equals(from)) edges.add(from + "\t" + to);
            }
        }
        Files.write(Path.of(args[1]), edges);
        Files.write(Path.of(args[1] + ".files"), new TreeSet<>(fileOf.values()));
        System.err.println(new HashSet<>(fileOf.values()).size() + " files, " + edges.size() + " edges, " + lost + " of " + classes.size() + " classes without one source file");
    }
}
