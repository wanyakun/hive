#!/usr/bin/env swift
import AppKit
import CoreGraphics
import Foundation
import ImageIO
import UniformTypeIdentifiers

// MARK: - Color Helpers

private func srgbColor(_ hex: UInt32, alpha: CGFloat = 1.0) -> CGColor {
    let r = CGFloat((hex >> 16) & 0xFF) / 255.0
    let g = CGFloat((hex >> 8) & 0xFF) / 255.0
    let b = CGFloat(hex & 0xFF) / 255.0
    return CGColor(colorSpace: CGColorSpace(name: CGColorSpace.sRGB)!, components: [r, g, b, alpha])!
}

private func makeGradient(colors: [(UInt32, CGFloat)], locations: [CGFloat]) -> CGGradient {
    let colorSpace = CGColorSpace(name: CGColorSpace.sRGB)!
    let cgColors = colors.map { srgbColor($0.0, alpha: $0.1) } as CFArray
    return CGGradient(colorsSpace: colorSpace, colors: cgColors, locations: locations)!
}

// MARK: - Geometry Helpers

/// Apple Big Sur / Sequoia G2-continuous curvature Squircle path.
/// Joins straight edges (curvature 0) smoothly via cubic Beziers onto a 36° circular corner crown (curvature 1/R).
private func continuousSquirclePath(in rect: CGRect, cornerRadius rawRadius: CGFloat) -> CGPath {
    let x0 = rect.minX
    let y0 = rect.minY
    let x1 = rect.maxX
    let y1 = rect.maxY

    let maxP = min(rect.width, rect.height) * 0.5
    let pFactor: CGFloat = 1.52866483
    let r = min(rawRadius, maxP / pFactor)
    let p = min(r * pFactor, maxP)

    let alpha: CGFloat = 27.0 * .pi / 180.0
    let tanHalf = tan(alpha * 0.5)
    let sinA = sin(alpha)
    let cosA = cos(alpha)

    // Exact G2 transition constants from straight edge to circular arc of radius r
    let x3c = r * (1.0 - sinA)
    let y3c = r * (1.0 - cosA)
    let x2c = r * (1.0 - tanHalf)
    let bLen = 0.75 * r * tanHalf * (1.0 + tanHalf * tanHalf)
    let x1c = min(x2c + bLen, p)

    let deg = CGFloat.pi / 180.0
    let path = CGMutablePath()

    // Bottom edge -> Bottom-right corner
    path.move(to: CGPoint(x: x0 + p, y: y0))
    path.addLine(to: CGPoint(x: x1 - p, y: y0))
    path.addCurve(
        to: CGPoint(x: x1 - x3c, y: y0 + y3c),
        control1: CGPoint(x: x1 - x1c, y: y0),
        control2: CGPoint(x: x1 - x2c, y: y0)
    )
    path.addArc(
        center: CGPoint(x: x1 - r, y: y0 + r),
        radius: r,
        startAngle: -63.0 * deg,
        endAngle: -27.0 * deg,
        clockwise: false
    )
    path.addCurve(
        to: CGPoint(x: x1, y: y0 + p),
        control1: CGPoint(x: x1, y: y0 + x2c),
        control2: CGPoint(x: x1, y: y0 + x1c)
    )

    // Right edge -> Top-right corner
    path.addLine(to: CGPoint(x: x1, y: y1 - p))
    path.addCurve(
        to: CGPoint(x: x1 - y3c, y: y1 - x3c),
        control1: CGPoint(x: x1, y: y1 - x1c),
        control2: CGPoint(x: x1, y: y1 - x2c)
    )
    path.addArc(
        center: CGPoint(x: x1 - r, y: y1 - r),
        radius: r,
        startAngle: 27.0 * deg,
        endAngle: 63.0 * deg,
        clockwise: false
    )
    path.addCurve(
        to: CGPoint(x: x1 - p, y: y1),
        control1: CGPoint(x: x1 - x2c, y: y1),
        control2: CGPoint(x: x1 - x1c, y: y1)
    )

    // Top edge -> Top-left corner
    path.addLine(to: CGPoint(x: x0 + p, y: y1))
    path.addCurve(
        to: CGPoint(x: x0 + x3c, y: y1 - y3c),
        control1: CGPoint(x: x0 + x1c, y: y1),
        control2: CGPoint(x: x0 + x2c, y: y1)
    )
    path.addArc(
        center: CGPoint(x: x0 + r, y: y1 - r),
        radius: r,
        startAngle: 117.0 * deg,
        endAngle: 153.0 * deg,
        clockwise: false
    )
    path.addCurve(
        to: CGPoint(x: x0, y: y1 - p),
        control1: CGPoint(x: x0, y: y1 - x2c),
        control2: CGPoint(x: x0, y: y1 - x1c)
    )

    // Left edge -> Bottom-left corner
    path.addLine(to: CGPoint(x: x0, y: y0 + p))
    path.addCurve(
        to: CGPoint(x: x0 + y3c, y: y0 + x3c),
        control1: CGPoint(x: x0, y: y0 + x1c),
        control2: CGPoint(x: x0, y: y0 + x2c)
    )
    path.addArc(
        center: CGPoint(x: x0 + r, y: y0 + r),
        radius: r,
        startAngle: 207.0 * deg,
        endAngle: 243.0 * deg,
        clockwise: false
    )
    path.addCurve(
        to: CGPoint(x: x0 + p, y: y0),
        control1: CGPoint(x: x0 + x2c, y: y0),
        control2: CGPoint(x: x0 + x1c, y: y0)
    )

    path.closeSubpath()
    return path
}

/// Flat-top rounded hexagon centered at `center` with circumradius `radius`.
private func roundedHexagonPath(center: CGPoint, radius: CGFloat, cornerRadius: CGFloat) -> CGPath {
    var vertices: [CGPoint] = []
    vertices.reserveCapacity(6)
    for i in 0..<6 {
        let angle = CGFloat(i) * (.pi / 3.0) // flat-top: vertices at 0°, 60°, 120°, 180°, 240°, 300°
        vertices.append(CGPoint(
            x: center.x + radius * cos(angle),
            y: center.y + radius * sin(angle)
        ))
    }

    let path = CGMutablePath()
    let firstMid = CGPoint(
        x: (vertices[5].x + vertices[0].x) * 0.5,
        y: (vertices[5].y + vertices[0].y) * 0.5
    )
    path.move(to: firstMid)

    for i in 0..<6 {
        let curr = vertices[i]
        let next = vertices[(i + 1) % 6]
        let nextMid = CGPoint(x: (curr.x + next.x) * 0.5, y: (curr.y + next.y) * 0.5)
        path.addArc(tangent1End: curr, tangent2End: nextMid, radius: cornerRadius)
    }
    path.closeSubpath()
    return path
}

// MARK: - Master Artwork Renderer (1024x1024 logical coordinates)

private func drawHiveArtwork(in ctx: CGContext, opticalSmallFactor: CGFloat) {
    // opticalSmallFactor: 0.0 for >=128px, up to 1.0 for 16px to preserve crisp stroke legibility at tiny sizes
    let center = CGPoint(x: 512.0, y: 512.0)
    let squircleRect = CGRect(x: 100.0, y: 100.0, width: 824.0, height: 824.0)
    let squircleRadius: CGFloat = 185.4
    let squircle = continuousSquirclePath(in: squircleRect, cornerRadius: squircleRadius)

    // 1. Ambient drop shadow under squircle (macOS Big Sur / Sequoia HIG)
    ctx.saveGState()
    ctx.setShadow(
        offset: CGSize(width: 0.0, height: -12.0),
        blur: 28.0,
        color: srgbColor(0x000000, alpha: 0.38)
    )
    ctx.addPath(squircle)
    ctx.setFillColor(srgbColor(0x090D16, alpha: 1.0))
    ctx.fillPath()
    ctx.restoreGState()

    // 2. Clipped interior plate & honeycomb matrix
    ctx.saveGState()
    ctx.addPath(squircle)
    ctx.clip()

    // 2a. Obsidian-navy base plate gradient (#0B101D -> #131C2E -> #090D16)
    let plateGradient = makeGradient(
        colors: [
            (0x0B101D, 1.0),
            (0x131C2E, 1.0),
            (0x0E1626, 1.0),
            (0x090D16, 1.0),
        ],
        locations: [0.0, 0.34, 0.70, 1.0]
    )
    ctx.drawLinearGradient(
        plateGradient,
        start: CGPoint(x: 512.0, y: squircleRect.maxY),
        end: CGPoint(x: 512.0, y: squircleRect.minY),
        options: [.drawsBeforeStartLocation, .drawsAfterEndLocation]
    )

    // 2b. Subtle overhead glass dome illumination (startRadius = 0 for seamless falloff)
    let topSheen = makeGradient(
        colors: [
            (0xE2EEFF, 0.085),
            (0x93C5FD, 0.028),
            (0x0B101D, 0.0),
        ],
        locations: [0.0, 0.45, 1.0]
    )
    ctx.drawRadialGradient(
        topSheen,
        startCenter: CGPoint(x: 512.0, y: 924.0),
        startRadius: 0.0,
        endCenter: CGPoint(x: 512.0, y: 780.0),
        endRadius: 540.0,
        options: [.drawsBeforeStartLocation]
    )

    // 2c. Ambient atmospheric glow behind the 7-cell matrix
    let cyanNebula = makeGradient(
        colors: [
            (0x2DD4BF, 0.14),
            (0x38BDF8, 0.08),
            (0x0B101D, 0.0),
        ],
        locations: [0.0, 0.52, 1.0]
    )
    ctx.drawRadialGradient(
        cyanNebula,
        startCenter: center,
        startRadius: 0.0,
        endCenter: center,
        endRadius: 450.0,
        options: [.drawsBeforeStartLocation]
    )

    let amberAura = makeGradient(
        colors: [
            (0xFBBF24, 0.30),
            (0xF59E0B, 0.13),
            (0xD97706, 0.0),
        ],
        locations: [0.0, 0.48, 1.0]
    )
    ctx.drawRadialGradient(
        amberAura,
        startCenter: center,
        startRadius: 0.0,
        endCenter: center,
        endRadius: 285.0,
        options: [.drawsBeforeStartLocation]
    )

    // 2d. Subtle precision orbital guide ring (visible at large sizes, unobtrusive at small)
    let outerDistance: CGFloat = 248.0
    let centerHexRadius: CGFloat = 152.0
    let outerHexRadius: CGFloat = 94.0

    let nodeAnglesDeg: [CGFloat] = [90.0, 30.0, -30.0, -90.0, -150.0, 150.0]
    let outerCenters: [CGPoint] = nodeAnglesDeg.map { deg in
        let rad = deg * .pi / 180.0
        return CGPoint(
            x: center.x + outerDistance * cos(rad),
            y: center.y + outerDistance * sin(rad)
        )
    }

    // Subtle concentric technical ring
    ctx.saveGState()
    ctx.setStrokeColor(srgbColor(0x38BDF8, alpha: 0.07))
    ctx.setLineWidth(2.0)
    ctx.addEllipse(in: CGRect(
        x: center.x - outerDistance,
        y: center.y - outerDistance,
        width: outerDistance * 2.0,
        height: outerDistance * 2.0
    ))
    ctx.strokePath()
    ctx.restoreGState()

    // 3. Peer-to-peer perimeter mesh lines connecting the 6 satellite nodes
    let meshGlowWidth: CGFloat = 8.0 + 3.0 * opticalSmallFactor
    let meshCoreWidth: CGFloat = 3.0 + 1.5 * opticalSmallFactor
    for i in 0..<6 {
        let a = outerCenters[i]
        let b = outerCenters[(i + 1) % 6]

        // Soft cyan mesh glow
        ctx.saveGState()
        ctx.setLineCap(.round)
        ctx.setLineWidth(meshGlowWidth)
        ctx.setStrokeColor(srgbColor(0x38BDF8, alpha: 0.16))
        ctx.setShadow(offset: .zero, blur: 10.0, color: srgbColor(0x2DD4BF, alpha: 0.35))
        ctx.move(to: a)
        ctx.addLine(to: b)
        ctx.strokePath()
        ctx.restoreGState()

        // Crisp cyan mesh core
        ctx.saveGState()
        ctx.setLineCap(.round)
        ctx.setLineWidth(meshCoreWidth)
        ctx.setStrokeColor(srgbColor(0x38BDF8, alpha: 0.42))
        ctx.move(to: a)
        ctx.addLine(to: b)
        ctx.strokePath()
        ctx.restoreGState()
    }

    // 4. Radial luminous neural / IPC links from Coordinator core to each of the 6 satellite nodes
    let ipcGlowWidth: CGFloat = 20.0 + 6.0 * opticalSmallFactor
    let ipcCoreWidth: CGFloat = 7.2 + 3.5 * opticalSmallFactor

    for nodeCenter in outerCenters {
        let dx = nodeCenter.x - center.x
        let dy = nodeCenter.y - center.y
        let len = hypot(dx, dy)
        let ux = dx / len
        let uy = dy / len

        // Start just inside coordinator face, end inside outer node face
        let startPt = CGPoint(x: center.x + ux * 118.0, y: center.y + uy * 118.0)
        let endPt = CGPoint(x: center.x + ux * (outerDistance - 68.0), y: center.y + uy * (outerDistance - 68.0))

        // Pass 1: luminous wide aura
        ctx.saveGState()
        let glowPath = CGMutablePath()
        glowPath.move(to: startPt)
        glowPath.addLine(to: endPt)
        ctx.addPath(glowPath.copy(strokingWithWidth: ipcGlowWidth, lineCap: .round, lineJoin: .round, miterLimit: 2.0))
        ctx.clip()
        let linkGlowGrad = makeGradient(
            colors: [
                (0xFBBF24, 0.58),
                (0x38BDF8, 0.46),
                (0x2DD4BF, 0.54),
            ],
            locations: [0.0, 0.52, 1.0]
        )
        ctx.drawLinearGradient(linkGlowGrad, start: startPt, end: endPt, options: [])
        ctx.restoreGState()

        // Pass 2: crisp bright IPC conduit core
        ctx.saveGState()
        let corePath = CGMutablePath()
        corePath.move(to: startPt)
        corePath.addLine(to: endPt)
        ctx.addPath(corePath.copy(strokingWithWidth: ipcCoreWidth, lineCap: .round, lineJoin: .round, miterLimit: 2.0))
        ctx.clip()
        let linkCoreGrad = makeGradient(
            colors: [
                (0xFEF08A, 0.98),
                (0x7DD3FC, 0.96),
                (0x5EEAD4, 0.98),
            ],
            locations: [0.0, 0.52, 1.0]
        )
        ctx.drawLinearGradient(linkCoreGrad, start: startPt, end: endPt, options: [])
        ctx.restoreGState()
    }

    // 5. Six outer dark-glass Worker honeycomb nodes
    let outerBorderWidth: CGFloat = 4.6 + 3.0 * opticalSmallFactor

    for (idx, nodeCenter) in outerCenters.enumerated() {
        let hexPath = roundedHexagonPath(center: nodeCenter, radius: outerHexRadius, cornerRadius: 17.5)
        let hexBounds = hexPath.boundingBoxOfPath

        // 5a. Elevated soft drop shadow
        ctx.saveGState()
        ctx.setShadow(
            offset: CGSize(width: 0.0, height: -8.0),
            blur: 18.0,
            color: srgbColor(0x020612, alpha: 0.65)
        )
        ctx.addPath(hexPath)
        ctx.setFillColor(srgbColor(0x0D1626, alpha: 1.0))
        ctx.fillPath()
        ctx.restoreGState()

        // 5b. Smoked dark-glass fill & subtle specular top sheen
        ctx.saveGState()
        ctx.addPath(hexPath)
        ctx.clip()

        let glassFill = makeGradient(
            colors: [
                (0x1C2B45, 0.96),
                (0x111B2E, 0.98),
                (0x0A111F, 1.0),
            ],
            locations: [0.0, 0.52, 1.0]
        )
        ctx.drawLinearGradient(
            glassFill,
            start: CGPoint(x: nodeCenter.x, y: hexBounds.maxY),
            end: CGPoint(x: nodeCenter.x, y: hexBounds.minY),
            options: []
        )

        // Subtle cyan inner bounce glow from node center
        let innerNodeGlow = makeGradient(
            colors: [
                (idx % 2 == 0 ? 0x2DD4BF : 0x38BDF8, 0.26),
                (0x38BDF8, 0.08),
                (0x0A111F, 0.0),
            ],
            locations: [0.0, 0.5, 1.0]
        )
        ctx.drawRadialGradient(
            innerNodeGlow,
            startCenter: nodeCenter,
            startRadius: 0.0,
            endCenter: nodeCenter,
            endRadius: outerHexRadius * 0.90,
            options: [.drawsBeforeStartLocation]
        )

        // Crisp top-edge glass reflection inside each satellite tile
        let topGlassBand = makeGradient(
            colors: [
                (0xFFFFFF, 0.14),
                (0xBAE6FD, 0.03),
                (0xFFFFFF, 0.0),
            ],
            locations: [0.0, 0.35, 1.0]
        )
        ctx.drawLinearGradient(
            topGlassBand,
            start: CGPoint(x: nodeCenter.x, y: hexBounds.maxY),
            end: CGPoint(x: nodeCenter.x, y: nodeCenter.y),
            options: []
        )
        ctx.restoreGState()

        // 5c. Electric cyan-teal gradient border stroke (#2DD4BF <-> #38BDF8) with soft neon rim glow
        ctx.saveGState()
        ctx.setShadow(offset: .zero, blur: 10.0, color: srgbColor(0x2DD4BF, alpha: 0.36))
        let strokeShape = hexPath.copy(
            strokingWithWidth: outerBorderWidth,
            lineCap: .round,
            lineJoin: .round,
            miterLimit: 2.0
        )
        ctx.addPath(strokeShape)
        ctx.clip()
        let rimGradient = makeGradient(
            colors: [
                (0x5EEAD4, 0.95),
                (0x2DD4BF, 0.92),
                (0x38BDF8, 0.88),
            ],
            locations: [0.0, 0.48, 1.0]
        )
        ctx.drawLinearGradient(
            rimGradient,
            start: CGPoint(x: hexBounds.minX, y: hexBounds.maxY),
            end: CGPoint(x: hexBounds.maxX, y: hexBounds.minY),
            options: []
        )
        ctx.restoreGState()

        // 5d. Glowing worker node core emblem (mini nested hex ring + luminous core dot)
        let innerMiniHex = roundedHexagonPath(center: nodeCenter, radius: 30.0, cornerRadius: 6.5)
        ctx.saveGState()
        ctx.addPath(innerMiniHex)
        ctx.setStrokeColor(srgbColor(0x38BDF8, alpha: 0.52))
        ctx.setLineWidth(2.6 + 1.4 * opticalSmallFactor)
        ctx.strokePath()
        ctx.restoreGState()

        // Core soft glow
        let coreHalo = makeGradient(
            colors: [
                (0xE0F2FE, 0.74),
                (0x2DD4BF, 0.38),
                (0x38BDF8, 0.0),
            ],
            locations: [0.0, 0.42, 1.0]
        )
        ctx.drawRadialGradient(
            coreHalo,
            startCenter: nodeCenter,
            startRadius: 0.0,
            endCenter: nodeCenter,
            endRadius: 35.0,
            options: [.drawsBeforeStartLocation]
        )

        // Bright sharp central worker dot
        let dotR: CGFloat = 11.5 + 4.0 * opticalSmallFactor
        let dotRect = CGRect(x: nodeCenter.x - dotR, y: nodeCenter.y - dotR, width: dotR * 2.0, height: dotR * 2.0)
        ctx.saveGState()
        ctx.addEllipse(in: dotRect)
        ctx.clip()
        let dotGrad = makeGradient(
            colors: [
                (0xF0FDFA, 1.0),
                (0x5EEAD4, 1.0),
                (0x38BDF8, 1.0),
            ],
            locations: [0.0, 0.55, 1.0]
        )
        ctx.drawRadialGradient(
            dotGrad,
            startCenter: CGPoint(x: nodeCenter.x - dotR * 0.25, y: nodeCenter.y + dotR * 0.25),
            startRadius: 0.0,
            endCenter: nodeCenter,
            endRadius: dotR * 1.1,
            options: [.drawsBeforeStartLocation]
        )
        ctx.restoreGState()

        // Luminous docking pin where the IPC conduit meets the outer node inward face
        let vx = center.x - nodeCenter.x
        let vy = center.y - nodeCenter.y
        let vLen = hypot(vx, vy)
        let dockPt = CGPoint(
            x: nodeCenter.x + (vx / vLen) * (outerHexRadius * 0.866),
            y: nodeCenter.y + (vy / vLen) * (outerHexRadius * 0.866)
        )
        let pinR: CGFloat = 5.5
        ctx.saveGState()
        ctx.setFillColor(srgbColor(0xCCFBF1, alpha: 0.96))
        ctx.setShadow(offset: .zero, blur: 6.0, color: srgbColor(0x2DD4BF, alpha: 0.88))
        ctx.fillEllipse(in: CGRect(x: dockPt.x - pinR, y: dockPt.y - pinR, width: pinR * 2.0, height: pinR * 2.0))
        ctx.restoreGState()
    }

    // 6. Central Coordinator Nucleus (Warm Amber Liquid-Gold Gradient #FBBF24 -> #F59E0B -> #D97706)
    let centerHex = roundedHexagonPath(center: center, radius: centerHexRadius, cornerRadius: 27.0)
    let centerBounds = centerHex.boundingBoxOfPath

    // 6a. Dual-layer golden aura + deep grounding shadow
    ctx.saveGState()
    ctx.setShadow(offset: .zero, blur: 36.0, color: srgbColor(0xF59E0B, alpha: 0.48))
    ctx.addPath(centerHex)
    ctx.setFillColor(srgbColor(0xF59E0B, alpha: 1.0))
    ctx.fillPath()
    ctx.restoreGState()

    ctx.saveGState()
    ctx.setShadow(offset: CGSize(width: 0.0, height: -10.0), blur: 24.0, color: srgbColor(0x04070E, alpha: 0.68))
    ctx.addPath(centerHex)
    ctx.setFillColor(srgbColor(0xD97706, alpha: 1.0))
    ctx.fillPath()
    ctx.restoreGState()

    // 6b. Rich amber-gold gradient fill + top specular sheen
    ctx.saveGState()
    ctx.addPath(centerHex)
    ctx.clip()

    let goldFill = makeGradient(
        colors: [
            (0xFCD34D, 1.0),
            (0xFBBF24, 1.0),
            (0xF59E0B, 1.0),
            (0xD97706, 1.0),
        ],
        locations: [0.0, 0.25, 0.62, 1.0]
    )
    ctx.drawLinearGradient(
        goldFill,
        start: CGPoint(x: center.x, y: centerBounds.maxY),
        end: CGPoint(x: center.x, y: centerBounds.minY),
        options: []
    )

    // Subtle sunlit radial core lift (startRadius = 0 for seamless highlight)
    let goldRadial = makeGradient(
        colors: [
            (0xFEF3C7, 0.36),
            (0xFBBF24, 0.08),
            (0xD97706, 0.0),
        ],
        locations: [0.0, 0.48, 1.0]
    )
    ctx.drawRadialGradient(
        goldRadial,
        startCenter: CGPoint(x: center.x, y: center.y + 84.0),
        startRadius: 0.0,
        endCenter: CGPoint(x: center.x, y: center.y + 34.0),
        endRadius: 175.0,
        options: [.drawsBeforeStartLocation]
    )

    // Crisp inner gold bevel highlight
    let innerGoldHex = roundedHexagonPath(center: center, radius: centerHexRadius - 2.2, cornerRadius: 25.0)
    ctx.saveGState()
    let bevelStroke = innerGoldHex.copy(strokingWithWidth: 4.0, lineCap: .round, lineJoin: .round, miterLimit: 2.0)
    ctx.addPath(bevelStroke)
    ctx.clip()
    let bevelGrad = makeGradient(
        colors: [
            (0xFEF9C3, 0.82),
            (0xFDE68A, 0.28),
            (0x92400E, 0.35),
        ],
        locations: [0.0, 0.45, 1.0]
    )
    ctx.drawLinearGradient(
        bevelGrad,
        start: CGPoint(x: center.x, y: centerBounds.maxY),
        end: CGPoint(x: center.x, y: centerBounds.minY),
        options: []
    )
    ctx.restoreGState()
    ctx.restoreGState() // end centerHex clip

    // 7. Bold Crisp Obsidian Terminal Prompt `>_` optically centered in Coordinator Nucleus
    let promptStroke: CGFloat = 25.5 + 5.5 * opticalSmallFactor

    let promptPath = CGMutablePath()
    // Chevron `>`
    promptPath.move(to: CGPoint(x: 428.0, y: 562.0))
    promptPath.addLine(to: CGPoint(x: 486.0, y: 520.0))
    promptPath.addLine(to: CGPoint(x: 428.0, y: 478.0))
    // Underscore `_`
    promptPath.move(to: CGPoint(x: 522.0, y: 478.0))
    promptPath.addLine(to: CGPoint(x: 594.0, y: 478.0))

    // Subtle lower gold rim deboss highlight (gives precision CNC-engraved crispness at 1024px)
    if opticalSmallFactor < 0.5 {
        ctx.saveGState()
        ctx.translateBy(x: 0.0, y: -2.5)
        ctx.addPath(promptPath)
        ctx.setStrokeColor(srgbColor(0xFEF3C7, alpha: 0.36))
        ctx.setLineWidth(promptStroke)
        ctx.setLineCap(.round)
        ctx.setLineJoin(.round)
        ctx.strokePath()
        ctx.restoreGState()
    }

    // Main deep obsidian `>_` strokes
    ctx.saveGState()
    ctx.addPath(promptPath)
    ctx.setStrokeColor(srgbColor(0x090D16, alpha: 1.0))
    ctx.setLineWidth(promptStroke)
    ctx.setLineCap(.round)
    ctx.setLineJoin(.round)
    ctx.strokePath()
    ctx.restoreGState()

    // 8. Refined 2px Top Glass Highlight Inner Stroke inside the Squircle
    let innerSquircleRect = squircleRect.insetBy(dx: 1.0, dy: 1.0)
    let innerSquircle = continuousSquirclePath(in: innerSquircleRect, cornerRadius: squircleRadius - 1.0)

    ctx.saveGState()
    let glassRimStroke = innerSquircle.copy(
        strokingWithWidth: 2.0 + 1.0 * opticalSmallFactor,
        lineCap: .round,
        lineJoin: .round,
        miterLimit: 2.0
    )
    ctx.addPath(glassRimStroke)
    ctx.clip()
    let topGlassRim = makeGradient(
        colors: [
            (0xFFFFFF, 0.38),
            (0xBAE6FD, 0.18),
            (0xFFFFFF, 0.045),
            (0x000000, 0.22),
        ],
        locations: [0.0, 0.22, 0.64, 1.0]
    )
    ctx.drawLinearGradient(
        topGlassRim,
        start: CGPoint(x: 512.0, y: squircleRect.maxY),
        end: CGPoint(x: 512.0, y: squircleRect.minY),
        options: []
    )
    ctx.restoreGState()

    ctx.restoreGState() // end outer squircle clip

    // 9. Hairline dark edge contour so the dark squircle remains razor-sharp on Light Mode backgrounds
    ctx.saveGState()
    ctx.addPath(squircle)
    ctx.setStrokeColor(srgbColor(0x04070E, alpha: 0.48))
    ctx.setLineWidth(1.5)
    ctx.strokePath()
    ctx.restoreGState()
}

// MARK: - Supersampled Rendering & PNG Export

private func renderIcon(pixelSize: Int) throws -> CGImage {
    let colorSpace = CGColorSpace(name: CGColorSpace.sRGB)!
    let bitmapInfo = CGImageAlphaInfo.premultipliedLast.rawValue

    // Supersample factor: 2x for large icons, 4x for small icons (<=64px) for ultra-clean anti-aliasing
    let ssFactor = pixelSize <= 64 ? 4 : 2
    let renderSize = pixelSize * ssFactor

    guard let hiCtx = CGContext(
        data: nil,
        width: renderSize,
        height: renderSize,
        bitsPerComponent: 8,
        bytesPerRow: 0,
        space: colorSpace,
        bitmapInfo: bitmapInfo
    ) else {
        throw NSError(domain: "HiveIconGen", code: 1, userInfo: [NSLocalizedDescriptionKey: "Failed to create high-res CGContext"])
    }

    hiCtx.setAllowsAntialiasing(true)
    hiCtx.setShouldAntialias(true)
    hiCtx.interpolationQuality = .high
    hiCtx.clear(CGRect(x: 0, y: 0, width: renderSize, height: renderSize))

    let scale = CGFloat(renderSize) / 1024.0
    hiCtx.scaleBy(x: scale, y: scale)

    // Smooth optical weight boost for 16px / 32px / 64px icons
    let opticalSmallFactor: CGFloat
    switch pixelSize {
    case ..<24: opticalSmallFactor = 1.0
    case 24..<48: opticalSmallFactor = 0.6
    case 48..<96: opticalSmallFactor = 0.25
    default: opticalSmallFactor = 0.0
    }

    drawHiveArtwork(in: hiCtx, opticalSmallFactor: opticalSmallFactor)

    guard let hiImage = hiCtx.makeImage() else {
        throw NSError(domain: "HiveIconGen", code: 2, userInfo: [NSLocalizedDescriptionKey: "Failed to snapshot high-res CGImage"])
    }

    guard let outCtx = CGContext(
        data: nil,
        width: pixelSize,
        height: pixelSize,
        bitsPerComponent: 8,
        bytesPerRow: 0,
        space: colorSpace,
        bitmapInfo: bitmapInfo
    ) else {
        throw NSError(domain: "HiveIconGen", code: 3, userInfo: [NSLocalizedDescriptionKey: "Failed to create output CGContext"])
    }

    outCtx.setAllowsAntialiasing(true)
    outCtx.setShouldAntialias(true)
    outCtx.interpolationQuality = .high
    outCtx.clear(CGRect(x: 0, y: 0, width: pixelSize, height: pixelSize))
    outCtx.draw(hiImage, in: CGRect(x: 0, y: 0, width: pixelSize, height: pixelSize))

    guard let outImage = outCtx.makeImage() else {
        throw NSError(domain: "HiveIconGen", code: 4, userInfo: [NSLocalizedDescriptionKey: "Failed to snapshot output CGImage"])
    }
    return outImage
}

private func writePNG(_ image: CGImage, to url: URL, dpi: Int = 72) throws {
    guard let destination = CGImageDestinationCreateWithURL(
        url as CFURL,
        UTType.png.identifier as CFString,
        1,
        nil
    ) else {
        throw NSError(domain: "HiveIconGen", code: 5, userInfo: [NSLocalizedDescriptionKey: "Failed to open PNG destination: \(url.path)"])
    }
    let properties: [CFString: Any] = [
        kCGImagePropertyDPIWidth: dpi,
        kCGImagePropertyDPIHeight: dpi,
    ]
    CGImageDestinationAddImage(destination, image, properties as CFDictionary)
    guard CGImageDestinationFinalize(destination) else {
        throw NSError(domain: "HiveIconGen", code: 6, userInfo: [NSLocalizedDescriptionKey: "Failed to finalize PNG: \(url.path)"])
    }
}

// MARK: - Main Execution

private func main() throws {
    let fm = FileManager.default
    let scriptURL = URL(fileURLWithPath: CommandLine.arguments[0]).standardizedFileURL
    let rootURL = scriptURL.deletingLastPathComponent().deletingLastPathComponent()
    let assetsDir = rootURL.appendingPathComponent("desktop/assets", isDirectory: true)
    try fm.createDirectory(at: assetsDir, withIntermediateDirectories: true)

    let tempRoot = assetsDir.appendingPathComponent(".iconset-tmp-\(UUID().uuidString)", isDirectory: true)
    let iconsetDir = tempRoot.appendingPathComponent("AppIcon.iconset", isDirectory: true)
    try fm.createDirectory(at: iconsetDir, withIntermediateDirectories: true)
    defer {
        try? fm.removeItem(at: tempRoot)
    }

    // Standard 10 Apple AppIcon.iconset entries
    let iconsetSpecs: [(name: String, pixels: Int, dpi: Int)] = [
        ("icon_16x16.png", 16, 72),
        ("icon_16x16@2x.png", 32, 144),
        ("icon_32x32.png", 32, 72),
        ("icon_32x32@2x.png", 64, 144),
        ("icon_128x128.png", 128, 72),
        ("icon_128x128@2x.png", 256, 144),
        ("icon_256x256.png", 256, 72),
        ("icon_256x256@2x.png", 512, 144),
        ("icon_512x512.png", 512, 72),
        ("icon_512x512@2x.png", 1024, 144),
    ]

    var renderedCache: [Int: CGImage] = [:]
    for spec in iconsetSpecs {
        let image: CGImage
        if let cached = renderedCache[spec.pixels] {
            image = cached
        } else {
            image = try renderIcon(pixelSize: spec.pixels)
            renderedCache[spec.pixels] = image
        }
        try writePNG(image, to: iconsetDir.appendingPathComponent(spec.name), dpi: spec.dpi)
    }

    // Persist preview PNGs for verification and docs
    let icon1024URL = assetsDir.appendingPathComponent("icon_1024.png")
    let icon128URL = assetsDir.appendingPathComponent("icon_128.png")
    try writePNG(renderedCache[1024]!, to: icon1024URL, dpi: 72)
    try writePNG(renderedCache[128]!, to: icon128URL, dpi: 72)

    // Package AppIcon.icns: prefer /usr/bin/iconutil, fall back to native Apple binary ICNS container
    // when running inside a restricted sandbox where iconutil XPC is unavailable.
    let icnsURL = assetsDir.appendingPathComponent("AppIcon.icns")
    if fm.fileExists(atPath: icnsURL.path) {
        try fm.removeItem(at: icnsURL)
    }

    var packagedWithIconutil = false
    let iconutilPath = "/usr/bin/iconutil"
    if fm.isExecutableFile(atPath: iconutilPath) {
        let proc = Process()
        proc.executableURL = URL(fileURLWithPath: iconutilPath)
        proc.arguments = ["-c", "icns", iconsetDir.path, "-o", icnsURL.path]
        let stderrPipe = Pipe()
        proc.standardError = stderrPipe
        try proc.run()
        proc.waitUntilExit()
        if proc.terminationStatus == 0 && fm.fileExists(atPath: icnsURL.path) {
            packagedWithIconutil = true
        }
    }

    if !packagedWithIconutil {
        let chunkSpecs: [(type: String, file: String)] = [
            ("icp4", "icon_16x16.png"),
            ("ic11", "icon_16x16@2x.png"),
            ("icp5", "icon_32x32.png"),
            ("ic12", "icon_32x32@2x.png"),
            ("ic07", "icon_128x128.png"),
            ("ic13", "icon_128x128@2x.png"),
            ("ic08", "icon_256x256.png"),
            ("ic14", "icon_256x256@2x.png"),
            ("ic09", "icon_512x512.png"),
            ("ic10", "icon_512x512@2x.png"),
        ]
        var body = Data()
        for chunk in chunkSpecs {
            let pngData = try Data(contentsOf: iconsetDir.appendingPathComponent(chunk.file))
            let tag = chunk.type.data(using: .ascii)!
            var chunkLen = UInt32(8 + pngData.count).bigEndian
            body.append(tag)
            body.append(Data(bytes: &chunkLen, count: 4))
            body.append(pngData)
        }
        var container = Data("icns".utf8)
        var totalLen = UInt32(8 + body.count).bigEndian
        container.append(Data(bytes: &totalLen, count: 4))
        container.append(body)
        try container.write(to: icnsURL, options: .atomic)
    }

    print("Generated macOS icon assets (\(packagedWithIconutil ? "iconutil" : "native-icns")):")
    print("  - \(icnsURL.path)")
    print("  - \(icon1024URL.path)")
    print("  - \(icon128URL.path)")
}

do {
    try main()
} catch {
    fputs("error: \(error.localizedDescription)\n", stderr)
    exit(1)
}
