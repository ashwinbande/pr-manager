import AppKit

// Build-time only: renders the 1024x1024 app icon PNG.
// Run: swift makeicon.swift <output.png>
// Placeholder mark: dark rounded square, white bold "PM".
// Replace by drawing your own art and saving a 1024 PNG instead.

let outPath = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "icon1024.png"
let size = NSSize(width: 1024, height: 1024)
let image = NSImage(size: size)
image.lockFocus()

let rect = NSRect(origin: .zero, size: size)
let radius: CGFloat = 220
let path = NSBezierPath(roundedRect: rect.insetBy(dx: 8, dy: 8), xRadius: radius, yRadius: radius)
let top = NSColor(srgbRed: 0.16, green: 0.32, blue: 0.62, alpha: 1)
let bottom = NSColor(srgbRed: 0.05, green: 0.10, blue: 0.28, alpha: 1)
top.set()
path.fill()
let gradient = NSGradient(starting: top, ending: bottom)!
gradient.draw(in: path, angle: 90)

let text = "PM" as NSString
let font = NSFont.systemFont(ofSize: 430, weight: .bold)
let attrs: [NSAttributedString.Key: Any] = [
    .font: font,
    .foregroundColor: NSColor.white,
]
let textSize = text.size(withAttributes: attrs)
let textRect = NSRect(
    x: (size.width - textSize.width) / 2,
    y: (size.height - textSize.height) / 2 + 24,
    width: textSize.width,
    height: textSize.height)
text.draw(in: textRect, withAttributes: attrs)
image.unlockFocus()

guard let tiff = image.tiffRepresentation,
      let rep = NSBitmapImageRep(data: tiff),
      let png = rep.representation(using: .png, properties: [:])
else {
    fputs("icon render failed\n", stderr)
    exit(1)
}
try! png.write(to: URL(fileURLWithPath: outPath))
print("wrote \(outPath)")
