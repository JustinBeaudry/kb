// On-device harness for the routing evaluation. One decision per invocation.
import Foundation
import FoundationModels

struct Action: Codable {
    let operation: String
    let argument: String
    let citation: String
}

struct Input: Decodable {
    let instructions: String
    let prompt: String
    let operations: [String]
}

struct Usage: Encodable {
    let input: Int
    let cachedInput: Int
    let output: Int
}

struct Decision: Encodable {
    let action: Action
    let usage: Usage?
}

@main
struct RoutingModel {
    static func main() async {
        do {
            guard case .available = SystemLanguageModel.default.availability else {
                throw NSError(domain: "SystemLanguageModel", code: 1, userInfo: [
                    NSLocalizedDescriptionKey: String(describing: SystemLanguageModel.default.availability)
                ])
            }
            let request = try JSONDecoder().decode(Input.self, from: FileHandle.standardInput.readDataToEndOfFile())
            let session = LanguageModelSession(model: SystemLanguageModel.default, instructions: request.instructions)
            let text = DynamicGenerationSchema(type: String.self)
            let schema = DynamicGenerationSchema(name: "Action", properties: [
                .init(name: "operation", schema: DynamicGenerationSchema(name: "Operation", anyOf: request.operations)),
                .init(name: "argument", description: "A search phrase, node identifier or new configuration integer, as required.", schema: text),
                .init(name: "citation", description: "For set or abstain, the exact supporting reference in the format path:line. Otherwise empty.", schema: text),
            ])
            let response = try await session.respond(to: request.prompt, schema: GenerationSchema(root: schema, dependencies: []),
                                                     options: GenerationOptions(sampling: .greedy))
            let action = try JSONDecoder().decode(Action.self, from: Data(response.content.jsonString.utf8))
            var usage: Usage?
            #if compiler(>=6.4)
            if #available(macOS 27, *) {
                usage = Usage(input: session.usage.input.totalTokenCount, cachedInput: session.usage.input.cachedTokenCount,
                              output: session.usage.output.totalTokenCount)
            }
            #endif
            let data = try JSONEncoder().encode(Decision(action: action, usage: usage))
            FileHandle.standardOutput.write(data)
        } catch {
            FileHandle.standardError.write(Data("\(error.localizedDescription)\n".utf8))
            exit(1)
        }
    }
}
