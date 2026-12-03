#if os(iOS)
@preconcurrency import AVFoundation
import SwiftUI
import UIKit

@MainActor
struct PairingQRScannerSheet: View {
    let onCode: @MainActor (String) throws -> Void
    let onCancel: @MainActor () -> Void

    private enum CameraState: Equatable {
        case checking
        case unavailable
        case denied
        case authorized
    }

    @State private var cameraState: CameraState = .checking
    @State private var scannerError: String?
    @State private var isPaused: Bool = false

    var body: some View {
        NavigationStack {
            ZStack {
                Color.black.ignoresSafeArea()

                switch cameraState {
                case .checking:
                    ProgressView("Checking camera...")
                        .tint(.white)
                        .foregroundStyle(.white)
                case .unavailable:
                    statusMessageView(
                        systemImage: "camera.slash",
                        title: "Camera Unavailable",
                        message: "No camera is available on this device. Close and use Paste pairing link instead.",
                        identifier: "pair-qr-unavailable"
                    )
                case .denied:
                    statusMessageView(
                        systemImage: "lock.shield",
                        title: "Camera Access Denied",
                        message: "Allow camera access in Settings to scan QR codes, or close and paste the pairing link.",
                        identifier: "pair-qr-denied"
                    )
                case .authorized:
                    QRScannerCameraRepresentable(
                        isPaused: isPaused,
                        onScannedCode: { code in
                            do {
                                try onCode(code)
                            } catch {
                                scannerError = error.localizedDescription
                                isPaused = true
                            }
                        },
                        onCameraError: { message in
                            scannerError = message
                            isPaused = true
                        }
                    )
                    .ignoresSafeArea()

                    VStack {
                        Spacer()
                        if let scannerError {
                            VStack(spacing: 10) {
                                Text(scannerError)
                                    .font(.caption)
                                    .foregroundStyle(.white)
                                    .multilineTextAlignment(.center)
                                    .accessibilityIdentifier("pair-qr-scan-error")
                                Button("Scan Again") {
                                    self.scannerError = nil
                                    self.isPaused = false
                                }
                                .buttonStyle(.borderedProminent)
                                .accessibilityIdentifier("pair-qr-retry-button")
                            }
                            .padding()
                            .background(.ultraThinMaterial, in: RoundedRectangle(cornerRadius: 12))
                            .padding()
                        } else {
                            Text("Point the camera at the pairing QR code in your Smush console.")
                                .font(.caption)
                                .foregroundStyle(.white)
                                .multilineTextAlignment(.center)
                                .padding(.horizontal, 16)
                                .padding(.vertical, 10)
                                .background(.black.opacity(0.6), in: Capsule())
                                .padding(.bottom, 24)
                        }
                    }
                }
            }
            .navigationTitle("Scan Pairing QR")
            .navigationBarTitleDisplayMode(.inline)
            .toolbar {
                ToolbarItem(placement: .cancellationAction) {
                    Button("Cancel") {
                        onCancel()
                    }
                    .accessibilityIdentifier("pair-qr-cancel-button")
                }
            }
            .task {
                await resolveCameraAvailability()
            }
        }
    }

    private func statusMessageView(
        systemImage: String,
        title: String,
        message: String,
        identifier: String
    ) -> some View {
        VStack(spacing: 12) {
            Image(systemName: systemImage)
                .font(.largeTitle)
                .foregroundStyle(.secondary)
            Text(title)
                .font(.headline)
                .foregroundStyle(.white)
            Text(message)
                .font(.caption)
                .foregroundStyle(.secondary)
                .multilineTextAlignment(.center)
                .padding(.horizontal)
                .accessibilityIdentifier(identifier)
            Button("Close") {
                onCancel()
            }
            .buttonStyle(.borderedProminent)
        }
        .padding()
    }

    private func resolveCameraAvailability() async {
        guard AVCaptureDevice.default(for: .video) != nil else {
            cameraState = .unavailable
            return
        }
        switch AVCaptureDevice.authorizationStatus(for: .video) {
        case .authorized:
            cameraState = .authorized
        case .notDetermined:
            let granted = await AVCaptureDevice.requestAccess(for: .video)
            cameraState = granted ? .authorized : .denied
        case .denied, .restricted:
            cameraState = .denied
        @unknown default:
            cameraState = .denied
        }
    }
}

@MainActor
private struct QRScannerCameraRepresentable: UIViewControllerRepresentable {
    let isPaused: Bool
    let onScannedCode: @MainActor (String) -> Void
    let onCameraError: @MainActor @Sendable (String) -> Void

    func makeCoordinator() -> Coordinator {
        Coordinator(onScannedCode: onScannedCode)
    }

    func makeUIViewController(context: Context) -> QRScannerViewController {
        let controller = QRScannerViewController()
        controller.coordinator = context.coordinator
        controller.onCameraError = onCameraError
        context.coordinator.isPaused = isPaused
        context.coordinator.onScannedCode = onScannedCode
        return controller
    }

    func updateUIViewController(_ uiViewController: QRScannerViewController, context: Context) {
        context.coordinator.isPaused = isPaused
        context.coordinator.onScannedCode = onScannedCode
        uiViewController.onCameraError = onCameraError
    }

    @MainActor
    final class Coordinator: NSObject, AVCaptureMetadataOutputObjectsDelegate {
        var isPaused: Bool = false
        var onScannedCode: @MainActor (String) -> Void

        init(onScannedCode: @escaping @MainActor (String) -> Void) {
            self.onScannedCode = onScannedCode
        }

        nonisolated func metadataOutput(
            _ output: AVCaptureMetadataOutput,
            didOutput metadataObjects: [AVMetadataObject],
            from connection: AVCaptureConnection
        ) {
            guard let readable = metadataObjects.first as? AVMetadataMachineReadableCodeObject,
                  readable.type == .qr,
                  let code = readable.stringValue else {
                return
            }
            Task { @MainActor [weak self] in
                guard let self, !self.isPaused else { return }
                self.onScannedCode(code)
            }
        }
    }
}

@MainActor
private final class QRScannerViewController: UIViewController {
    weak var coordinator: QRScannerCameraRepresentable.Coordinator?
    var onCameraError: @MainActor @Sendable (String) -> Void = { _ in }

    private let sessionController = CaptureSessionController()
    private var previewLayer: AVCaptureVideoPreviewLayer?

    override func viewDidLoad() {
        super.viewDidLoad()
        view.backgroundColor = .black

        let layer = AVCaptureVideoPreviewLayer(session: sessionController.session)
        layer.videoGravity = .resizeAspectFill
        layer.frame = view.bounds
        view.layer.addSublayer(layer)
        self.previewLayer = layer

        if let coordinator {
            let errorCallback = onCameraError
            sessionController.configureAndStart(delegate: coordinator) { message in
                Task { @MainActor in
                    errorCallback(message)
                }
            }
        }
    }

    override func viewDidLayoutSubviews() {
        super.viewDidLayoutSubviews()
        previewLayer?.frame = view.bounds
    }

    override func viewWillAppear(_ animated: Bool) {
        super.viewWillAppear(animated)
        sessionController.startIfConfigured()
    }

    override func viewWillDisappear(_ animated: Bool) {
        super.viewWillDisappear(animated)
        sessionController.stop()
    }
}

private final class WeakMetadataDelegateBox: @unchecked Sendable {
    weak var delegate: (any AVCaptureMetadataOutputObjectsDelegate)?

    init(delegate: any AVCaptureMetadataOutputObjectsDelegate) {
        self.delegate = delegate
    }
}

private final class CaptureSessionController: @unchecked Sendable {
    let session = AVCaptureSession()
    private let queue = DispatchQueue(label: "dev.smush.pairing.qr.session")
    private var isConfigured = false

    func configureAndStart(
        delegate: any AVCaptureMetadataOutputObjectsDelegate,
        onError: @escaping @Sendable (String) -> Void
    ) {
        let delegateBox = WeakMetadataDelegateBox(delegate: delegate)
        queue.async { [self] in
            if !isConfigured {
                session.beginConfiguration()
                defer { session.commitConfiguration() }

                guard let device = AVCaptureDevice.default(for: .video) else {
                    onError("Camera is unavailable on this device.")
                    return
                }

                let input: AVCaptureDeviceInput
                do {
                    input = try AVCaptureDeviceInput(device: device)
                } catch {
                    onError("Unable to access camera: \(error.localizedDescription)")
                    return
                }

                guard session.canAddInput(input) else {
                    onError("Unable to configure camera input.")
                    return
                }
                session.addInput(input)

                let output = AVCaptureMetadataOutput()
                guard session.canAddOutput(output) else {
                    onError("Unable to configure QR scanner output.")
                    return
                }
                session.addOutput(output)
                if let resolvedDelegate = delegateBox.delegate {
                    output.setMetadataObjectsDelegate(resolvedDelegate, queue: .main)
                }
                guard output.availableMetadataObjectTypes.contains(.qr) else {
                    onError("QR code scanning is not supported on this device.")
                    return
                }
                output.metadataObjectTypes = [.qr]
                isConfigured = true
            }

            if !session.isRunning {
                session.startRunning()
            }
        }
    }

    func startIfConfigured() {
        queue.async { [self] in
            if isConfigured && !session.isRunning {
                session.startRunning()
            }
        }
    }

    func stop() {
        queue.async { [self] in
            if session.isRunning {
                session.stopRunning()
            }
        }
    }
}
#endif
