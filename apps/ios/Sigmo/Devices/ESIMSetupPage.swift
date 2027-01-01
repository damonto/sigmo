import SwiftUI

struct ESIMSetupPage<Content: View>: View {
    var symbol: String? = "antenna.radiowaves.left.and.right"
    let title: String
    var description = ""
    @ViewBuilder var content: () -> Content
    @Environment(\.dynamicTypeSize) private var dynamicTypeSize

    var body: some View {
        GeometryReader { geometry in
            ScrollView {
                VStack(alignment: .leading, spacing: 28) {
                    if let symbol {
                        Image(systemName: symbol)
                            .font(.system(size: 72, weight: .light)).foregroundStyle(.tint)
                            .frame(height: 76).frame(maxWidth: .infinity)
                            .padding(.bottom, 16).accessibilityHidden(true)
                    }
                    VStack(alignment: .leading, spacing: 4) {
                        Text(detailText(title)).font(.title3.bold())
                            .accessibilityAddTraits(.isHeader)
                        if !description.isEmpty {
                            Text(description).font(.body).foregroundStyle(.secondary)
                                .fixedSize(horizontal: false, vertical: true)
                        }
                    }
                    .multilineTextAlignment(.leading)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    content()
                }
                // The native header moves up when the keyboard reduces the available height.
                .padding(.top, symbol == nil ? max(112, geometry.size.height * 0.28) : (geometry.size.height > 600 ? 96 : 24))
                .padding(.horizontal, dynamicTypeSize.isAccessibilitySize ? 16 : 38)
                .padding(.bottom, 24)
                .frame(maxWidth: 560).frame(maxWidth: .infinity, alignment: .top)
            }
            .scrollDismissesKeyboard(.interactively)
        }
    }
}

struct ESIMSetupGroup<Content: View>: View {
    @ViewBuilder var content: () -> Content

    var body: some View {
        VStack(alignment: .leading, spacing: 0, content: content)
            .padding(.horizontal, 16)
            .frame(maxWidth: .infinity, alignment: .leading)
            .background(Color(uiColor: .secondarySystemGroupedBackground), in: .rect(cornerRadius: 28))
            .buttonStyle(.plain)
    }
}
